// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Broadband Connection Settings page (Network Settings > Network
// Connections > Broadband Connection Settings, chunks 4683 and 6385) edits
// cgi_net_connections.js's wan_mtu_enable, wan_mtu, wan_proto, wan_disable,
// the static address in wan_dhcp4_* and uci_wan_dhcp4_*, wan_ip4over_enable,
// wan_ip4over_mask, wan_dns_enable, dns_auto_enable, wan_static_dns,
// firewall_enable and firewall6_enable, and saves them in one request with
// action ui_verizon_broad_settings and action_params "<M>,<W>,<F>,<D>",
// waiting 15 s (ApplyBroadbandSetting, [6385@49647]; SaveBroadSetting,
// [6385@47152]). Its Release and Renew buttons are actions, not settings, and
// its MoCA WAN block isn't on the CR1000B.
//
// The MAC Cloning page (Network Settings > MAC Cloning, chunk 1174) edits
// cgi_wan_mac_clone.js's macClone_enable and macClone_mac, and saves them
// with action ui_wan, waiting 15 s (saveButton, [1174@7750]): its own write.

// wanIPv4Modes are the Internet Protocol select's options ([6385@10741]):
// No IPv4 Address, Obtain IPv4 Address Automatically, Use the following IPv4
// Address.
var wanIPv4Modes = []string{"none", "dhcp", "static"}

// wanDNSModes are the IPv4 DNS radio's options ([6385@20822]).
var wanDNSModes = map[string]string{"automatic": "dns_auto", "manual": "dns_manual", "none": "dns_none"}

var wanMACPattern = regexp.MustCompile(`^([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}$`)

type wanModel struct {
	ID                        types.String `tfsdk:"id"`
	MTUMode                   types.String `tfsdk:"mtu_mode"`
	MTU                       types.Int64  `tfsdk:"mtu"`
	IPv4Mode                  types.String `tfsdk:"ipv4_mode"`
	IPv4Address               types.String `tfsdk:"ipv4_address"`
	IPv4SubnetMask            types.String `tfsdk:"ipv4_subnet_mask"`
	IPv4Gateway               types.String `tfsdk:"ipv4_gateway"`
	SubnetMaskOverrideEnabled types.Bool   `tfsdk:"subnet_mask_override_enabled"`
	SubnetMaskOverride        types.String `tfsdk:"subnet_mask_override"`
	DNSMode                   types.String `tfsdk:"dns_mode"`
	DNSServers                types.List   `tfsdk:"dns_servers"`
	FirewallEnabled           types.Bool   `tfsdk:"firewall_enabled"`
	MACAddress                types.String `tfsdk:"mac_address"`
}

// NewWANResource returns `cr1000_wan`.
func NewWANResource() resource.Resource {
	attrs := map[string]schema.Attribute{
		"id": idAttribute(),
		"ipv4_mode": storedString("How the WAN gets its IPv4 address: "+quoted(wanIPv4Modes)+" (`wan_proto`, and "+
			"`wan_disable` for `none`). `none` leaves the WAN without IPv4 and blanks its address keys. In bridge mode "+
			"(`cr1000_lan`'s `bridge_mode`) it reads `none`, as the page shows, and can't be changed.",
			stringvalidator.OneOf(wanIPv4Modes...)),
		"ipv4_address": storedString("The static IPv4 address (`uci_wan_dhcp4_addr`, also written to "+
			"`wan_dhcp4_addr`), with `ipv4_mode = \"static\"`, which requires it; null in the other modes.",
			connIPv4Validator()),
		"ipv4_subnet_mask": storedString("The static address's subnet mask (`uci_wan_dhcp4_mask`, also written to "+
			"`wan_dhcp4_mask`), with `ipv4_mode = \"static\"`, which requires it; null in the other modes.",
			connMaskValidator(32)),
		"ipv4_gateway": storedString("The static default gateway (`uci_wan_dhcp4_gateway`, also written to "+
			"`wan_dhcp4_gateway`), in the address's subnet, with `ipv4_mode = \"static\"`, which requires it; null in "+
			"the other modes.", connIPv4Validator()),
		"subnet_mask_override_enabled": storedBool("Whether the subnet mask DHCP gives is overridden " +
			"(`wan_ip4over_enable`), with `ipv4_mode = \"dhcp\"`; null in the other modes."),
		"subnet_mask_override": storedString("The overriding subnet mask (`wan_ip4over_mask`), with "+
			"`subnet_mask_override_enabled = true`, which requires it; null otherwise, as turning the override off "+
			"stores 0.0.0.0.", connMaskValidator(32)),
		"dns_mode": storedString("Where the WAN's IPv4 DNS servers come from (`wan_dns_enable`, "+
			"`dns_auto_enable`): "+quoted(enumNames(wanDNSModes))+". `automatic` needs `ipv4_mode = \"dhcp\"`. Null "+
			"with `ipv4_mode = \"none\"`.", stringvalidator.OneOf(enumNames(wanDNSModes)...)),
		"dns_servers": connDNSAttribute("Up to two IPv4 DNS servers (`wan_static_dns`), with `dns_mode = \"manual\"`, "+
			"which requires them (an empty list is none); null in the other modes. Neither may be the router's LAN "+
			"address.", connIPv4Validator()),
		"firewall_enabled": storedBool("Whether the Internet Connection Firewall is on (`firewall_enable`). Saving " +
			"it writes `firewall6_enable` too, so the IPv4 and IPv6 firewalls go on and off together."),
		"mac_address": storedString("The WAN's MAC address, as MAC Cloning sets it: the cloned address "+
			"(`macClone_mac`, with `macClone_enable`), or the factory one (`szWanDefaultMAC`), which turns cloning off. "+
			"Six colon-separated pairs of hexadecimal digits; the router stores them in upper case.", stringvalidator.RegexMatches(wanMACPattern, "must be six colon-separated pairs of hexadecimal digits")),
	}
	connMTUAttributes(attrs, "wan")
	return &singleton[wanModel]{
		name:  "wan",
		what:  "the WAN settings",
		pages: []string{connPage, connMACPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's broadband (WAN) connection, as Network Settings > Network Connections > " +
				"Broadband Connection Settings and Network Settings > MAC Cloning set it: its MTU, IPv4 address, DNS " +
				"servers, firewall, and MAC address. The router has one: creating this resource adopts its settings, and " +
				"destroying it changes nothing.",
			Attributes: attrs,
		},
		read:       wanRead,
		validate:   wanValidate,
		modifyPlan: wanModifyPlan,
		writes:     wanWrites,
	}
}

// wanModeOf is the Internet Protocol select's initial value ([6385@39279]):
// dhcp or static while the WAN is neither bridged nor disabled, else none.
func wanModeOf(p pages) types.String {
	if !p.has(connPage, "wan_proto") {
		return types.StringNull()
	}
	if p.value(connPage, "wan_br_enable") != "0" || p.value(connPage, "wan_disable") == "1" {
		return types.StringValue("none")
	}
	if p.value(connPage, "wan_proto") == "dhcp" {
		return types.StringValue("dhcp")
	}
	return types.StringValue("static")
}

// wanDNSModeOf is the DNS radio's initial value ([6385@39964]).
func wanDNSModeOf(p pages) string {
	switch {
	case p.value(connPage, "wan_dns_enable") != "1":
		return "none"
	case p.value(connPage, "dns_auto_enable") == "1":
		return "automatic"
	default:
		return "manual"
	}
}

// wanStatic reads a static address key: the uci_ copy, which holds the
// setting, or the live key when that is empty.
func wanStatic(p pages, key string) types.String {
	if v := connString(p, connPage, "uci_"+key); !v.IsNull() {
		return v
	}
	return connString(p, connPage, key)
}

// wanDefaultMAC is the factory WAN MAC, "" when the page doesn't give it.
func wanDefaultMAC(p pages) string {
	var mac string
	if err := p.rod(connMACPage, "szWanDefaultMAC", &mac); err != nil {
		return ""
	}
	return mac
}

func wanRead(p pages, prior *wanModel) (*wanModel, error) {
	m := &wanModel{
		ID:                        keepID(prior.ID),
		IPv4Mode:                  wanModeOf(p),
		IPv4Address:               types.StringNull(),
		IPv4SubnetMask:            types.StringNull(),
		IPv4Gateway:               types.StringNull(),
		SubnetMaskOverrideEnabled: types.BoolNull(),
		SubnetMaskOverride:        types.StringNull(),
		DNSMode:                   types.StringNull(),
		DNSServers:                types.ListNull(types.StringType),
		FirewallEnabled:           p.flagValue(connPage, "firewall_enable"),
		MACAddress:                types.StringNull(),
	}
	var err error
	if m.MTUMode, m.MTU, err = connReadMTU(p, "wan"); err != nil {
		return nil, err
	}
	switch m.IPv4Mode.ValueString() {
	case "static":
		m.IPv4Address = wanStatic(p, "wan_dhcp4_addr")
		m.IPv4SubnetMask = wanStatic(p, "wan_dhcp4_mask")
		m.IPv4Gateway = wanStatic(p, "wan_dhcp4_gateway")
	case "dhcp":
		m.SubnetMaskOverrideEnabled = p.flagValue(connPage, "wan_ip4over_enable")
		if m.SubnetMaskOverrideEnabled.ValueBool() {
			m.SubnetMaskOverride = p.stringValue(connPage, "wan_ip4over_mask")
		}
	}
	if m.IPv4Mode.ValueString() != "none" && !m.IPv4Mode.IsNull() && p.has(connPage, "wan_dns_enable") {
		m.DNSMode = types.StringValue(wanDNSModeOf(p))
		if m.DNSMode.ValueString() == "manual" {
			m.DNSServers = connDNSList(p.value(connPage, "wan_static_dns"))
		}
	}
	if p.has(connMACPage, "macClone_enable") {
		mac := wanDefaultMAC(p)
		if clone := p.value(connMACPage, "macClone_mac"); p.value(connMACPage, "macClone_enable") == "1" &&
			len(strings.Split(clone, ":")) == 6 {
			mac = clone
		}
		if mac != "" {
			m.MACAddress = types.StringValue(mac)
			// The router stores upper case; keep the configuration's spelling.
			if connKnown(prior.MACAddress) && strings.EqualFold(prior.MACAddress.ValueString(), mac) {
				m.MACAddress = prior.MACAddress
			}
		}
	}
	return m, nil
}

func wanValidate(config *wanModel, diags *diag.Diagnostics) {
	connValidateMTU(config.MTUMode, config.MTU, diags)
	mode := config.IPv4Mode
	static := map[string]types.String{
		"ipv4_address": config.IPv4Address, "ipv4_subnet_mask": config.IPv4SubnetMask, "ipv4_gateway": config.IPv4Gateway,
	}
	if connKnown(mode) {
		for name, v := range static {
			if mode.ValueString() == "static" && v.IsNull() {
				diags.AddAttributeError(path.Root(name), "Missing static address", "ipv4_mode = \"static\" requires "+name+".")
			}
			if mode.ValueString() != "static" && connKnown(v) {
				diags.AddAttributeError(path.Root(name), "Static address without static mode", name+" goes with ipv4_mode = \"static\".")
			}
		}
		if mode.ValueString() != "dhcp" && (connKnown(config.SubnetMaskOverrideEnabled) || connKnown(config.SubnetMaskOverride)) {
			diags.AddAttributeError(path.Root("subnet_mask_override_enabled"), "Override without DHCP",
				"The subnet mask override goes with ipv4_mode = \"dhcp\".")
		}
		if mode.ValueString() == "none" && (connKnown(config.DNSMode) || connKnown(config.DNSServers)) {
			diags.AddAttributeError(path.Root("dns_mode"), "DNS without IPv4", "The DNS settings need an ipv4_mode other than \"none\".")
		}
		if mode.ValueString() == "static" && config.DNSMode.ValueString() == "automatic" {
			diags.AddAttributeError(path.Root("dns_mode"), "Automatic DNS with a static address",
				"With ipv4_mode = \"static\", the page offers dns_mode \"manual\" and \"none\".")
		}
	}
	if a, g, m := config.IPv4Address, config.IPv4Gateway, config.IPv4SubnetMask; connKnown(a) && connKnown(g) && connKnown(m) {
		if a.ValueString() == "0.0.0.0" {
			diags.AddAttributeError(path.Root("ipv4_address"), "Invalid address", "The static address can't be 0.0.0.0.")
		} else if !connInSubnet(a.ValueString(), g.ValueString(), m.ValueString()) {
			diags.AddAttributeError(path.Root("ipv4_gateway"), "Gateway outside the subnet",
				"Under the subnet mask, the address and the gateway must be in one subnet.")
		}
	}
	if on := config.SubnetMaskOverrideEnabled; connKnown(on) {
		if on.ValueBool() && config.SubnetMaskOverride.IsNull() {
			diags.AddAttributeError(path.Root("subnet_mask_override"), "Missing override", "subnet_mask_override_enabled = true requires subnet_mask_override.")
		}
		if !on.ValueBool() && connKnown(config.SubnetMaskOverride) {
			diags.AddAttributeError(path.Root("subnet_mask_override"), "Override turned off", "subnet_mask_override goes with subnet_mask_override_enabled = true.")
		}
	}
	if dns := config.DNSMode; connKnown(dns) {
		if dns.ValueString() == "manual" && config.DNSServers.IsNull() {
			diags.AddAttributeError(path.Root("dns_servers"), "Missing DNS servers", "dns_mode = \"manual\" requires dns_servers.")
		}
		if dns.ValueString() != "manual" && connKnown(config.DNSServers) {
			diags.AddAttributeError(path.Root("dns_servers"), "DNS servers without manual mode", "dns_servers goes with dns_mode = \"manual\".")
		}
	}
}

func wanModifyPlan(plan, state *wanModel) {
	str := func(f func(*wanModel) types.String) types.String { return connStateString(state, f) }
	if connLeft(plan.MTUMode, str(func(m *wanModel) types.String { return m.MTUMode }), "manual") {
		plan.MTU = types.Int64Null()
	}
	stateMode := str(func(m *wanModel) types.String { return m.IPv4Mode })
	if connLeft(plan.IPv4Mode, stateMode, "static") {
		plan.IPv4Address, plan.IPv4SubnetMask, plan.IPv4Gateway = types.StringNull(), types.StringNull(), types.StringNull()
	}
	if connLeft(plan.IPv4Mode, stateMode, "dhcp") {
		plan.SubnetMaskOverrideEnabled, plan.SubnetMaskOverride = types.BoolNull(), types.StringNull()
	}
	if connLeft(plan.IPv4Mode, stateMode, "dhcp", "static") {
		plan.DNSMode, plan.DNSServers = types.StringNull(), types.ListNull(types.StringType)
	}
	if connLeft(plan.DNSMode, str(func(m *wanModel) types.String { return m.DNSMode }), "manual") {
		plan.DNSServers = types.ListNull(types.StringType)
	}
	if state != nil && state.SubnetMaskOverrideEnabled.ValueBool() && connKnown(plan.SubnetMaskOverrideEnabled) &&
		!plan.SubnetMaskOverrideEnabled.ValueBool() {
		plan.SubnetMaskOverride = types.StringNull()
	}
}

// wanDiffers reports whether a known plan value differs from the router's.
func wanDiffers(plan, router types.String) bool {
	return connKnown(plan) && !plan.Equal(router)
}

func wanWrites(p pages, plan, _, _ *wanModel) ([]client.Write, error) {
	var writes []client.Write
	cur, err := wanRead(p, &wanModel{})
	if err != nil {
		return nil, err
	}
	if w, err := wanBroadWrite(p, plan, cur); err != nil {
		return nil, err
	} else if w != nil {
		writes = append(writes, *w)
	}
	if w := wanMACWrite(p, plan, cur); w != nil {
		writes = append(writes, *w)
	}
	return writes, nil
}

// wanBroadWrite is Broadband Connection Settings' save.
func wanBroadWrite(p pages, plan, cur *wanModel) (*client.Write, error) {
	c := newChanges(p)
	if err := connWriteMTU(c, p, "wan", plan.MTUMode, plan.MTU); err != nil {
		return nil, err
	}
	initMode := cur.IPv4Mode.ValueString()
	mode := connEffective(plan.IPv4Mode, initMode)
	planDNS, dnsKnown := connDNSValues(plan.DNSServers)
	curDNS, _ := connDNSValues(cur.DNSServers)
	modeChanged := mode != initMode
	staticChanged := wanDiffers(plan.IPv4Address, cur.IPv4Address) || wanDiffers(plan.IPv4SubnetMask, cur.IPv4SubnetMask) ||
		wanDiffers(plan.IPv4Gateway, cur.IPv4Gateway)
	overrideChanged := (connKnown(plan.SubnetMaskOverrideEnabled) && !plan.SubnetMaskOverrideEnabled.Equal(cur.SubnetMaskOverrideEnabled)) ||
		wanDiffers(plan.SubnetMaskOverride, cur.SubnetMaskOverride)
	dnsModeChanged := wanDiffers(plan.DNSMode, cur.DNSMode)
	dnsChanged := dnsKnown && !slices.Equal(planDNS, curDNS)
	firewallChanged := connKnown(plan.FirewallEnabled) && !plan.FirewallEnabled.Equal(cur.FirewallEnabled)
	if c.empty() && !modeChanged && !staticChanged && !overrideChanged && !dnsModeChanged && !dnsChanged && !firewallChanged {
		return nil, nil
	}

	bridged := p.value(connPage, "wan_br_enable") == "1"
	switch {
	case bridged && (modeChanged || staticChanged || overrideChanged || dnsModeChanged || dnsChanged):
		return nil, errors.New("bridge mode is on (`cr1000_lan`'s bridge_mode): the WAN's IPv4 and DNS settings can't be changed")
	case mode != "static" && staticChanged:
		return nil, errors.New("the static address takes effect only with ipv4_mode = \"static\"")
	case mode != "dhcp" && overrideChanged:
		return nil, errors.New("the subnet mask override takes effect only with ipv4_mode = \"dhcp\"")
	case mode == "none" && (dnsModeChanged || dnsChanged):
		return nil, errors.New("the DNS settings take effect only with an ipv4_mode other than \"none\"")
	}

	// The form as the page would hold it after the plan's edits.
	dnsMode := connEffective(plan.DNSMode, wanDNSModeOf(p))
	if mode == "static" && dnsMode == "automatic" {
		return nil, errors.New("with ipv4_mode = \"static\", dns_mode must be \"manual\" or \"none\"")
	}
	var stored [2]string
	copy(stored[:], strings.Split(p.value(connPage, "wan_static_dns"), "|"))
	halves := stored
	if dnsChanged {
		halves = [2]string{}
		copy(halves[:], planDNS)
	}
	lanIP := p.value(connPage, "lan_ip")
	if dnsMode == "manual" && lanIP != "" && (halves[0] == lanIP || halves[1] == lanIP) {
		return nil, fmt.Errorf("a WAN DNS server can't be the router's LAN address, %s", lanIP)
	}
	overrideOn := cur.SubnetMaskOverrideEnabled.ValueBool()
	if connKnown(plan.SubnetMaskOverrideEnabled) {
		overrideOn = plan.SubnetMaskOverrideEnabled.ValueBool()
	}
	overrideMask := p.value(connPage, "wan_ip4over_mask")
	if overrideOn && connKnown(plan.SubnetMaskOverride) {
		overrideMask = plan.SubnetMaskOverride.ValueString()
	}
	address := connEffective(plan.IPv4Address, cur.IPv4Address.ValueString())
	mask := connEffective(plan.IPv4SubnetMask, cur.IPv4SubnetMask.ValueString())
	gateway := connEffective(plan.IPv4Gateway, cur.IPv4Gateway.ValueString())
	firewall := cur.FirewallEnabled.ValueBool()
	if connKnown(plan.FirewallEnabled) {
		firewall = plan.FirewallEnabled.ValueBool()
	}

	// The flags ([6385@41065]): W is the IP mode, a static address that differs
	// from the loaded one, or for DHCP an override mask other than 0.0.0.0 or a
	// changed override switch, as the page computes it; D the DNS mode or a
	// server; F the firewall.
	w := modeChanged
	switch mode {
	case "static":
		w = w || address != p.value(connPage, "wan_dhcp4_addr") || mask != p.value(connPage, "wan_dhcp4_mask") ||
			gateway != p.value(connPage, "wan_dhcp4_gateway")
	case "dhcp":
		formMask := overrideMask
		if !overrideOn {
			formMask = p.value(connPage, "wan_ip4over_mask")
		}
		w = w || formMask != "0.0.0.0" || connFlag(overrideOn) != connFlag(p.value(connPage, "wan_ip4over_enable") == "1")
	}
	d := mode != "none" && (dnsMode != wanDNSModeOf(p) || dnsMode == "manual" && halves != stored)

	// SaveBroadSetting ([6385@47152]).
	if !bridged {
		dnsAuto := p.value(connPage, "ip6wan_DnsAuto") == "1"
		if mode == "none" {
			c.set(connPage, "wan_disable", "1")
			for _, key := range []string{"wan_dhcp4_addr", "uci_wan_dhcp4_addr", "wan_dhcp4_mask", "uci_wan_dhcp4_mask",
				"wan_dhcp4_gateway", "uci_wan_dhcp4_gateway"} {
				connSetIfPresent(c, p, connPage, key, "")
			}
			if dnsAuto {
				connSetIfPresent(c, p, connPage, "wan_ip6_auto_dnslist",
					strings.ReplaceAll(p.value(connPage, "wan_ip6_dnslist"), " ", "|"))
			}
		} else {
			if dnsAuto {
				connSetIfPresent(c, p, connPage, "wan_ip6_auto_dnslist", "")
			}
			c.set(connPage, "wan_disable", "0")
			if mode == "dhcp" {
				if overrideOn {
					c.set(connPage, "wan_ip4over_enable", "1")
					c.set(connPage, "wan_ip4over_mask", overrideMask)
				} else {
					c.set(connPage, "wan_ip4over_enable", "0")
					c.set(connPage, "wan_ip4over_mask", "0.0.0.0")
				}
				c.set(connPage, "wan_proto", "dhcp")
			} else {
				for key, v := range map[string]string{"addr": address, "mask": mask, "gateway": gateway} {
					c.set(connPage, "wan_dhcp4_"+key, v)
					connSetIfPresent(c, p, connPage, "uci_wan_dhcp4_"+key, v)
				}
				c.set(connPage, "wan_proto", "static")
			}
		}
		if mode != "none" {
			switch dnsMode {
			case "manual":
				c.set(connPage, "wan_dns_enable", "1")
				c.set(connPage, "dns_auto_enable", "0")
				c.set(connPage, "wan_static_dns", halves[0]+"|"+halves[1])
			case "automatic":
				c.set(connPage, "wan_dns_enable", "1")
				c.set(connPage, "dns_auto_enable", "1")
				c.set(connPage, "wan_static_dns", "")
			default:
				c.set(connPage, "wan_dns_enable", "0")
				c.set(connPage, "dns_auto_enable", "0")
				c.set(connPage, "wan_static_dns", "")
			}
		}
	}
	c.set(connPage, "firewall_enable", connFlag(firewall))
	connSetIfPresent(c, p, connPage, "firewall6_enable", connFlag(firewall))

	params := "0," + connFlag(w) + "," + connFlag(firewallChanged) + "," + connFlag(d)
	return &client.Write{Action: "ui_verizon_broad_settings", Params: params, Changes: c.list(), Wait: 15 * time.Second}, nil
}

// wanMACWrite is MAC Cloning's save ([1174@7750]): the factory address turns
// cloning off, any other is cloned in upper case.
func wanMACWrite(p pages, plan, cur *wanModel) *client.Write {
	if !connKnown(plan.MACAddress) || strings.EqualFold(plan.MACAddress.ValueString(), cur.MACAddress.ValueString()) {
		return nil
	}
	mac := strings.ToUpper(plan.MACAddress.ValueString())
	c := newChanges(p)
	if strings.EqualFold(mac, wanDefaultMAC(p)) {
		c.set(connMACPage, "macClone_enable", "0")
		c.set(connMACPage, "macClone_mac", "")
	} else {
		c.set(connMACPage, "macClone_enable", "1")
		c.set(connMACPage, "macClone_mac", mac)
	}
	return &client.Write{Action: "ui_wan", Changes: c.list(), Wait: 15 * time.Second}
}
