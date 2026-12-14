// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The IPv6 Configuration Controls page (Network Settings > IPv6, chunks 4683
// and 7307, module 3276) edits cgi_ipv6.js. Its Apply (saveButton,
// [7307@35183]) sends a chain of requests that depends on the switch and the
// WAN mode, each a write here, all to apply_abstract.cgi:
//
//   - IPv6 off: ipv6_disable with action_params 1 for WAN mode None, else 0,
//     waiting 5 s.
//   - DHCPv6-PD and Static (Manually Configure): ipv6_restart with
//     action_params R, waiting 9 s.
//   - None: wan_ipv6_none with action_params 1 when the switch changed, else
//     0, waiting 5 s; then ipv6_addrclear, waiting 5 s.
//   - Static (Auto-Configure): from another mode, wan_ipv6_auto_conf with
//     action_params modechange, waiting 2 s; then (or alone, when already in
//     it) ipv6_restart with R, waiting 9 s.
//   - Then, when the ICMPv6 echo box changed, ui_ping6_wan2lan, waiting 3 s
//     (sub_option_form, [7307@42516]).
//
// R is 0 when the switch, the WAN mode, DHCPv6-PD's DNS radio or a static WAN
// address or gateway changed, else 1 (checkIfWAN6SettingIsChange,
// [7307@51046]). The interface resets no key between the requests of a
// chain, so each carries every key the save changed, the ping request adding
// its own; these writes send the same.
//
// Not reproduced: the select's own chain when Static (Auto-Configure) is
// picked, which the page sends before Apply (its watcher, [7307@31698]); the
// Apply chain above does the same job, as the page does when the mode is
// already auto-configuration. The page then polls cgi_ipv6.js while
// ip6autoConfig is 1; that is status, which this resource doesn't wait for.
// Release and Renew are actions, not settings.

// ipv6WANModes is the IPv6 WAN Configuration select ([7307@2024]).
var ipv6WANModes = map[string]string{
	"none": "disable", "dhcpv6_pd": "dhcpv6", "static_auto": "autoconf", "static_manual": "static",
}

// ipv6DNSModes is DHCPv6-PD's DNS radio, ip6wan_DnsAuto.
var ipv6DNSModes = map[string]string{"automatic": "1", "manual": "0"}

// ipv6LANModes is the IPv6 LAN Configuration select ([7307@17464]).
var ipv6LANModes = map[string]string{"stateless": "1", "stateful": "0"}

var (
	ipv6HexPool  = regexp.MustCompile(`^[0-9a-f]{1,4}$`)
	ipv6SubnetID = regexp.MustCompile(`^[0-9a-f]{1,2}$`)
)

type ipv6Model struct {
	ID                   types.String `tfsdk:"id"`
	Enabled              types.Bool   `tfsdk:"enabled"`
	WANMode              types.String `tfsdk:"wan_mode"`
	DNSMode              types.String `tfsdk:"dns_mode"`
	DNSServers           types.List   `tfsdk:"dns_servers"`
	WANAssignedPrefix    types.String `tfsdk:"wan_assigned_prefix"`
	WANAddress           types.String `tfsdk:"wan_address"`
	WANGateway           types.String `tfsdk:"wan_gateway"`
	LANMode              types.String `tfsdk:"lan_mode"`
	LANPrefix            types.String `tfsdk:"lan_prefix"`
	LANAddress           types.String `tfsdk:"lan_address"`
	LANPoolStart         types.String `tfsdk:"lan_pool_start"`
	LANPoolEnd           types.String `tfsdk:"lan_pool_end"`
	LANAddressLifetime   types.Int64  `tfsdk:"lan_address_lifetime_minutes"`
	SubnetID             types.String `tfsdk:"subnet_id"`
	RALifetime           types.Int64  `tfsdk:"router_advertisement_lifetime_minutes"`
	AllowWANEchoRequests types.Bool   `tfsdk:"allow_wan_echo_requests"`
	DelegatedPrefix      types.String `tfsdk:"delegated_prefix"`
	CurrentLANPrefix     types.String `tfsdk:"current_lan_prefix"`
}

// NewIPv6Resource returns `cr1000_ipv6`.
func NewIPv6Resource() resource.Resource {
	hexPool := stringvalidator.RegexMatches(ipv6HexPool, "must be 1 to 4 lower-case hexadecimal digits")
	return &singleton[ipv6Model]{
		name:  "ipv6",
		what:  "the IPv6 settings",
		pages: []string{connIPv6Page},
		schema: schema.Schema{
			MarkdownDescription: "The router's IPv6 settings, as Network Settings > IPv6 (IPv6 Configuration Controls) " +
				"sets them. Each apply sends the page's chain of requests (`ipv6_restart` and the like). Values " +
				"that belong to one mode are null in the others. The router has one: creating this resource adopts " +
				"its settings, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"delegated_prefix": schema.StringAttribute{
					MarkdownDescription: "The prefix the router holds by DHCPv6 prefix delegation, the page's Delegated " +
						"Prefix (`ipv6_wan_prefix` and `ipv6_wan_prefix_len`), as `addr/len`, or null without one. " +
						"Read-only: the ISP assigns it, and may change it.",
					Computed: true,
				},
				"current_lan_prefix": schema.StringAttribute{
					MarkdownDescription: "The prefix the router advertises on the LAN (`ip6lan0_guaPrefix` and " +
						"`ip6lan0_guaPrefixLen`), as `addr/len`, or null without one. Read-only: with `wan_mode = " +
						"\"dhcpv6_pd\"` it comes from `delegated_prefix`, and changes with it. A configuration can build LAN " +
						"hosts' GUAs from it, such as `cr1000_pinholes`' internal addresses, so that they follow it.",
					Computed: true,
				},
				"enabled": storedBool("Whether IPv6 is on (`ip6eb_all`). While it is off, only this and " +
					"`allow_wan_echo_requests` can change. `cr1000_lan`'s bridge mode turns it off."),
				"wan_mode": storedString("How the WAN gets IPv6 (`ip6wan_proto`): "+quoted(enumNames(ipv6WANModes))+
					" (the page's None, DHCPv6-PD, Static (Auto-Configure) and Static (Manually Configure)). "+
					"`static_auto` asks the network for a static configuration.",
					stringvalidator.OneOf(enumNames(ipv6WANModes)...)),
				"dns_mode": storedString("Where DHCPv6-PD's DNS servers come from (`ip6wan_DnsAuto`): "+
					quoted(enumNames(ipv6DNSModes))+". Only with `wan_mode = \"dhcpv6_pd\"`; the static modes always "+
					"use `dns_servers`.", stringvalidator.OneOf(enumNames(ipv6DNSModes)...)),
				"dns_servers": connDNSAttribute("Up to two IPv6 DNS servers (`ip6wan_staticDns`), with "+
					"`dns_mode = \"manual\"` (which requires them) or a static `wan_mode`; null otherwise.",
					connIPv6Validator()),
				"wan_assigned_prefix": storedString("The prefix assigned to the router (`ip6wan_UserdefinedWanPrefix`), "+
					"as `addr/len` with a length of 16 to 128, or `\"\"` for none. Only with `wan_mode = \"static_manual\"`.",
					connCheck{what: "\"\" or an IPv6 prefix as `addr/len`, with a length from 16 to 128", ok: func(s string) bool {
						_, n, ok := connIPv6Prefix(s)
						return s == "" || ok && n >= 16 && n <= 128
					}}),
				"wan_address": storedString("The WAN's static address and prefix length (`ip6wan_staticAddr`), as "+
					"`addr/len` with a length of 16 to 128. Saving it also writes its network to `ip6wan_staticPrefix`. "+
					"Only with `wan_mode = \"static_manual\"`, which requires it.", connIPv6PrefixValidator(16, 128)),
				"wan_gateway": storedString("The WAN's static default gateway (`ip6wan_staticGw`). Only with "+
					"`wan_mode = \"static_manual\"`, which requires it.", connIPv6Validator()),
				"lan_mode": storedString("How LAN devices get addresses (`ip6lan0_mode`): "+quoted(enumNames(ipv6LANModes))+
					" (`stateful` is DHCPv6).", stringvalidator.OneOf(enumNames(ipv6LANModes)...)),
				"lan_prefix": storedString("The LAN's static prefix (`ip6lan0_guaPrefix_static` and "+
					"`ip6lan0_guaPrefixLen_static`), as `addr/len`: a length of 16 to 128 with `static_manual`, or 16 to 64 "+
					"with nothing set past the first 64 bits with `static_auto`. Only with those modes, which require it.",
					connIPv6PrefixValidator(16, 128)),
				"lan_address": storedString("The router's static LAN address (`ip6lan0_guaAddr_static`), written as "+
					"`lan_prefix`'s address followed by the rest, so it must begin with that text. Only with a static "+
					"`wan_mode`, which requires it.", connIPv6Validator()),
				"lan_pool_start": storedString("The first address of the DHCPv6 pool (`ip6d_lan0_poolS`), 1 to 4 "+
					"lower-case hexadecimal digits. Only with `lan_mode = \"stateful\"`, which requires it.", hexPool),
				"lan_pool_end": storedString("The last address of the DHCPv6 pool (`ip6d_lan0_poolE`), not below the "+
					"first. Only with `lan_mode = \"stateful\"`, which requires it.", hexPool),
				"lan_address_lifetime_minutes": storedInt64("The DHCPv6 address lifetime in minutes, 3 to 150 "+
					"(`ip6d_lan0_vdLifetime`, stored in seconds). Only with `lan_mode = \"stateful\"`, which requires it.",
					int64validator.Between(3, 150)),
				"subnet_id": storedString("The LAN's subnet ID within the delegated prefix (`ip6lan_subid0`, also "+
					"written to `ip6lan_subid1`), 1 or 2 lower-case hexadecimal digits up to `fa`. Only with "+
					"`wan_mode = \"dhcpv6_pd\"`.", connCheck{what: "1 or 2 lower-case hexadecimal digits up to fa",
					ok: func(s string) bool {
						n, err := strconv.ParseUint(s, 16, 8)
						return ipv6SubnetID.MatchString(s) && err == nil && n <= 0xfa
					}}),
				"router_advertisement_lifetime_minutes": storedInt64("The router advertisements' lifetime in minutes, "+
					"0 to 150 (`ip6lan0_radvd_lifetime`, stored in seconds).", int64validator.Between(0, 150)),
				"allow_wan_echo_requests": storedBool("Whether ICMPv6 echo requests from the WAN may reach LAN devices " +
					"at their global addresses (`ip6wantolan_ping`, stored inverted as the page reads it: 0 allows them)."),
			},
		},
		read:       ipv6Read,
		validate:   ipv6Validate,
		modifyPlan: ipv6ModifyPlan,
		writes:     ipv6Writes,
	}
}

// ipv6Minutes reads a seconds key in whole minutes, as the page shows it
// (parseInt(seconds / 60)).
func ipv6Minutes(p pages, key string) (types.Int64, error) {
	s, err := p.int64Value(connIPv6Page, key)
	if err != nil || s.IsNull() {
		return s, err
	}
	return types.Int64Value(s.ValueInt64() / 60), nil
}

func ipv6Read(p pages, prior *ipv6Model) (*ipv6Model, error) {
	pg := connIPv6Page
	m := &ipv6Model{
		ID:                   keepID(prior.ID),
		Enabled:              p.flagValue(pg, "ip6eb_all"),
		WANMode:              p.enumValue(pg, "ip6wan_proto", ipv6WANModes),
		DNSMode:              types.StringNull(),
		DNSServers:           types.ListNull(types.StringType),
		WANAssignedPrefix:    types.StringNull(),
		WANAddress:           types.StringNull(),
		WANGateway:           types.StringNull(),
		LANMode:              p.enumValue(pg, "ip6lan0_mode", ipv6LANModes),
		LANPrefix:            types.StringNull(),
		LANAddress:           types.StringNull(),
		LANPoolStart:         types.StringNull(),
		LANPoolEnd:           types.StringNull(),
		LANAddressLifetime:   types.Int64Null(),
		SubnetID:             types.StringNull(),
		AllowWANEchoRequests: p.invertedValue(pg, "ip6wantolan_ping"),
		DelegatedPrefix:      ipv6StatusPrefix(p, "ipv6_wan_prefix", "ipv6_wan_prefix_len"),
		CurrentLANPrefix:     ipv6StatusPrefix(p, "ip6lan0_guaPrefix", "ip6lan0_guaPrefixLen"),
	}
	var err error
	if m.RALifetime, err = ipv6Minutes(p, "ip6lan0_radvd_lifetime"); err != nil {
		return nil, err
	}
	mode := m.WANMode.ValueString()
	if mode == "dhcpv6_pd" {
		m.DNSMode = p.enumValue(pg, "ip6wan_DnsAuto", ipv6DNSModes)
		m.SubnetID = p.stringValue(pg, "ip6lan_subid0")
	}
	if mode == "static_auto" || mode == "static_manual" || m.DNSMode.ValueString() == "manual" {
		m.DNSServers = connDNSList(p.value(pg, "ip6wan_staticDns"))
	}
	if mode == "static_manual" {
		m.WANAssignedPrefix = types.StringValue(connString(p, pg, "ip6wan_UserdefinedWanPrefix").ValueString())
		m.WANAddress = connString(p, pg, "ip6wan_staticAddr")
		m.WANGateway = connString(p, pg, "ip6wan_staticGw")
	}
	if mode == "static_auto" || mode == "static_manual" {
		if pfx := connString(p, pg, "ip6lan0_guaPrefix_static"); !pfx.IsNull() {
			m.LANPrefix = types.StringValue(pfx.ValueString() + "/" + p.value(pg, "ip6lan0_guaPrefixLen_static"))
		}
		m.LANAddress = connString(p, pg, "ip6lan0_guaAddr_static")
	}
	if m.LANMode.ValueString() == "stateful" {
		m.LANPoolStart = p.stringValue(pg, "ip6d_lan0_poolS")
		m.LANPoolEnd = p.stringValue(pg, "ip6d_lan0_poolE")
		if m.LANAddressLifetime, err = ipv6Minutes(p, "ip6d_lan0_vdLifetime"); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// ipv6Only reports an error for each value given outside the mode it needs.
func ipv6Only(diags *diag.Diagnostics, need string, values map[string]interface {
	IsNull() bool
	IsUnknown() bool
}) {
	for name, v := range values {
		if connKnown(v) {
			diags.AddAttributeError(path.Root(name), "Value outside its mode", name+" goes with "+need+".")
		}
	}
}

// ipv6Require reports an error for each value missing in a mode that needs
// it.
func ipv6Require(diags *diag.Diagnostics, mode string, values map[string]interface{ IsNull() bool }) {
	for name, v := range values {
		if v.IsNull() {
			diags.AddAttributeError(path.Root(name), "Missing value", mode+" requires "+name+".")
		}
	}
}

func ipv6Validate(config *ipv6Model, diags *diag.Diagnostics) {
	type val = interface {
		IsNull() bool
		IsUnknown() bool
	}
	type req = interface{ IsNull() bool }
	if mode := config.WANMode; connKnown(mode) {
		m := mode.ValueString()
		if m != "dhcpv6_pd" {
			ipv6Only(diags, "wan_mode = \"dhcpv6_pd\"", map[string]val{"dns_mode": config.DNSMode, "subnet_id": config.SubnetID})
		}
		if m != "static_manual" {
			ipv6Only(diags, "wan_mode = \"static_manual\"", map[string]val{
				"wan_assigned_prefix": config.WANAssignedPrefix, "wan_address": config.WANAddress, "wan_gateway": config.WANGateway,
			})
		} else {
			ipv6Require(diags, "wan_mode = \"static_manual\"", map[string]req{"wan_address": config.WANAddress, "wan_gateway": config.WANGateway})
		}
		if m != "static_manual" && m != "static_auto" {
			ipv6Only(diags, "a static wan_mode", map[string]val{"lan_prefix": config.LANPrefix, "lan_address": config.LANAddress})
		} else {
			ipv6Require(diags, "wan_mode = \""+m+"\"", map[string]req{"lan_prefix": config.LANPrefix, "lan_address": config.LANAddress})
		}
		if m == "none" {
			ipv6Only(diags, "a wan_mode other than \"none\"", map[string]val{"dns_servers": config.DNSServers})
		}
		if m == "static_auto" && connKnown(config.LANPrefix) {
			if err := ipv6AutoPrefix(config.LANPrefix.ValueString()); err != nil {
				diags.AddAttributeError(path.Root("lan_prefix"), "Invalid LAN prefix", err.Error())
			}
		}
	}
	if dns := config.DNSMode; connKnown(dns) {
		if dns.ValueString() == "manual" {
			ipv6Require(diags, "dns_mode = \"manual\"", map[string]req{"dns_servers": config.DNSServers})
		} else {
			ipv6Only(diags, "dns_mode = \"manual\" or a static wan_mode", map[string]val{"dns_servers": config.DNSServers})
		}
	}
	if lan := config.LANMode; connKnown(lan) {
		pools := map[string]val{
			"lan_pool_start": config.LANPoolStart, "lan_pool_end": config.LANPoolEnd,
			"lan_address_lifetime_minutes": config.LANAddressLifetime,
		}
		if lan.ValueString() == "stateful" {
			ipv6Require(diags, "lan_mode = \"stateful\"", map[string]req{
				"lan_pool_start": config.LANPoolStart, "lan_pool_end": config.LANPoolEnd,
				"lan_address_lifetime_minutes": config.LANAddressLifetime,
			})
		} else {
			ipv6Only(diags, "lan_mode = \"stateful\"", pools)
		}
	}
	if s, e := config.LANPoolStart, config.LANPoolEnd; connKnown(s) && connKnown(e) {
		if err := ipv6CheckPool(s.ValueString(), e.ValueString()); err != nil {
			diags.AddAttributeError(path.Root("lan_pool_end"), "Invalid pool", err.Error())
		}
	}
	if pfx, addr := config.LANPrefix, config.LANAddress; connKnown(pfx) && connKnown(addr) {
		if err := ipv6CheckLANAddress(pfx.ValueString(), addr.ValueString()); err != nil {
			diags.AddAttributeError(path.Root("lan_address"), "Invalid LAN address", err.Error())
		}
	}
}

// ipv6AutoPrefix is Static (Auto-Configure)'s LAN prefix check
// ([7307@49532]): a length of 16 to 64, and nothing set past the first 64
// bits.
func ipv6AutoPrefix(prefix string) error {
	addr, n, ok := connIPv6Prefix(prefix)
	if !ok || n < 16 || n > 64 {
		return fmt.Errorf("with wan_mode = \"static_auto\", the LAN prefix %s needs a length from 16 to 64", prefix)
	}
	a, _ := connIPv6(addr)
	if b := a.As16(); slices.ContainsFunc(b[8:], func(x byte) bool { return x != 0 }) {
		return fmt.Errorf("with wan_mode = \"static_auto\", the LAN prefix %s can't set bits past the first 64", prefix)
	}
	return nil
}

// ipv6CheckPool is the stateful pool's check: start not above end, compared
// as numbers ([7307@49911]; DHCPv6 Settings' string comparison is a bug).
func ipv6CheckPool(start, end string) error {
	s, err1 := strconv.ParseUint(start, 16, 16)
	e, err2 := strconv.ParseUint(end, 16, 16)
	if err1 == nil && err2 == nil && s > e {
		return fmt.Errorf("the pool's start %s is above its end %s", start, end)
	}
	return nil
}

// ipv6CheckLANAddress checks that the LAN address is the prefix's address
// text followed by the rest, as the page builds it.
func ipv6CheckLANAddress(prefix, address string) error {
	addr, _, ok := connIPv6Prefix(prefix)
	if ok && !strings.HasPrefix(address, addr) {
		return fmt.Errorf("the LAN address %s must begin with the LAN prefix's address, %s", address, addr)
	}
	return nil
}

func ipv6ModifyPlan(plan, state *ipv6Model) {
	str := func(f func(*ipv6Model) types.String) types.String { return connStateString(state, f) }
	stateMode := str(func(m *ipv6Model) types.String { return m.WANMode })
	if connLeft(plan.WANMode, stateMode, "dhcpv6_pd") {
		plan.DNSMode, plan.SubnetID = types.StringNull(), types.StringNull()
	}
	if connLeft(plan.WANMode, stateMode, "static_manual") {
		plan.WANAssignedPrefix, plan.WANAddress, plan.WANGateway = types.StringNull(), types.StringNull(), types.StringNull()
	}
	if connLeft(plan.WANMode, stateMode, "static_manual", "static_auto") {
		plan.LANPrefix, plan.LANAddress = types.StringNull(), types.StringNull()
	}
	if connLeft(plan.WANMode, stateMode, "dhcpv6_pd", "static_manual", "static_auto") ||
		connLeft(plan.DNSMode, str(func(m *ipv6Model) types.String { return m.DNSMode }), "manual") {
		plan.DNSServers = types.ListNull(types.StringType)
	}
	if connLeft(plan.LANMode, str(func(m *ipv6Model) types.String { return m.LANMode }), "stateful") {
		plan.LANPoolStart, plan.LANPoolEnd, plan.LANAddressLifetime = types.StringNull(), types.StringNull(), types.Int64Null()
	}
}

// ipv6Form is the page's form after the plan's edits.
type ipv6Form struct {
	on, allow                        bool
	proto, dnsAuto, lanMode, subnet  string
	dns                              [2]string
	assigned, wanAddr, wanGw         string
	lanPrefix, lanPrefixLen, lanAddr string
	poolS, poolE                     string
	lifetimeMinutes, raMinutes       int64
	wanChanged, lanPrefixChanged     bool
}

func ipv6Writes(p pages, plan, _, _ *ipv6Model) ([]client.Write, error) {
	pg := connIPv6Page
	cur, err := ipv6Read(p, &ipv6Model{})
	if err != nil {
		return nil, err
	}
	str := func(v, c types.String) bool { return connKnown(v) && !v.Equal(c) }
	i64 := func(v, c types.Int64) bool { return connKnown(v) && !v.Equal(c) }
	planDNS, dnsKnown := connDNSValues(plan.DNSServers)
	curDNS, _ := connDNSValues(cur.DNSServers)
	changed := map[string]bool{
		"enabled":  connKnown(plan.Enabled) && !plan.Enabled.Equal(cur.Enabled),
		"allow":    connKnown(plan.AllowWANEchoRequests) && !plan.AllowWANEchoRequests.Equal(cur.AllowWANEchoRequests),
		"wan_mode": str(plan.WANMode, cur.WANMode),
		"dns_mode": str(plan.DNSMode, cur.DNSMode),
		"dns":      dnsKnown && !slices.Equal(planDNS, curDNS),
		"wan":      str(plan.WANAssignedPrefix, cur.WANAssignedPrefix) || str(plan.WANAddress, cur.WANAddress) || str(plan.WANGateway, cur.WANGateway),
		"lan_mode": str(plan.LANMode, cur.LANMode),
		"lan":      str(plan.LANPrefix, cur.LANPrefix) || str(plan.LANAddress, cur.LANAddress),
		"pool":     str(plan.LANPoolStart, cur.LANPoolStart) || str(plan.LANPoolEnd, cur.LANPoolEnd) || i64(plan.LANAddressLifetime, cur.LANAddressLifetime),
		"subnet":   str(plan.SubnetID, cur.SubnetID),
		"ra":       i64(plan.RALifetime, cur.RALifetime),
	}
	if !slices.Contains(slices.Collect(maps.Values(changed)), true) {
		return nil, nil
	}

	f, err := ipv6FormOf(p, plan, planDNS, dnsKnown)
	if err != nil {
		return nil, err
	}
	storedProto := p.value(pg, "ip6wan_proto")
	storedOn := p.value(pg, "ip6eb_all") == "1"
	if storedProto == "autoconf" && p.value(pg, "ip6autoConfig") == "1" && (f.on != storedOn || f.proto != storedProto) {
		return nil, errors.New("the router is auto-configuring IPv6 (ip6autoConfig is 1): enabled and wan_mode can't change until it is done")
	}
	if !f.on {
		for _, k := range []string{"wan_mode", "dns_mode", "dns", "wan", "lan_mode", "lan", "pool", "subnet", "ra"} {
			if changed[k] {
				return nil, errors.New("IPv6 is off: only allow_wan_echo_requests can change while enabled is false")
			}
		}
	}
	static, auto, dhcp := f.proto == "static", f.proto == "autoconf", f.proto == "dhcpv6"
	switch {
	case !dhcp && (changed["dns_mode"] || changed["subnet"]):
		return nil, errors.New("dns_mode and subnet_id take effect only with wan_mode = \"dhcpv6_pd\"")
	case !static && changed["wan"]:
		return nil, errors.New("the static WAN settings take effect only with wan_mode = \"static_manual\"")
	case !static && !auto && changed["lan"]:
		return nil, errors.New("lan_prefix and lan_address take effect only with a static wan_mode")
	case changed["dns"] && (f.proto == "disable" || dhcp && f.dnsAuto == "1"):
		return nil, errors.New("dns_servers take effect only with dns_mode = \"manual\" or a static wan_mode")
	case f.lanMode != "0" && changed["pool"]:
		return nil, errors.New("the DHCPv6 pool takes effect only with lan_mode = \"stateful\"")
	}
	if static || auto {
		if err := ipv6CheckLANAddress(f.lanPrefix+"/"+f.lanPrefixLen, f.lanAddr); err != nil {
			return nil, err
		}
	}

	// The keys the save sets ([7307@35183]), sent where they differ.
	c := newChanges(p)
	opt := func(key, v string) { connSetIfPresent(c, p, pg, key, v) }
	opt("ip6lan0_prefix_changed", connFlag(f.lanPrefixChanged))
	r := connFlag(!f.wanChanged)
	var chain []client.Write
	if !f.on {
		c.set(pg, "ip6eb_all", "0")
		opt("ip6_disable_wan", "1")
		chain = []client.Write{{Action: "ipv6_disable", Params: connFlag(f.proto == "disable"), Wait: 5 * time.Second}}
	} else {
		c.set(pg, "ip6eb_all", "1")
		opt("ip6_disable_wan", connFlag(f.proto == "disable"))
		pools := func() {
			if f.lanMode == "0" {
				c.set(pg, "ip6d_lan0_poolS", f.poolS)
				c.set(pg, "ip6d_lan0_poolE", f.poolE)
				c.set(pg, "ip6d_lan0_vdLifetime", strconv.FormatInt(60*f.lifetimeMinutes, 10))
				// The page also writes ip6d_lan1_poolS and ip6d_lan1_poolE as
				// stored, and ip6d_lan1_vdLifetime as 60 times its stored
				// seconds, which grows at every save; all three are left as the
				// router has them.
			}
		}
		lanStatic := func() {
			c.set(pg, "ip6lan0_guaPrefix_static", f.lanPrefix)
			c.set(pg, "ip6lan0_guaPrefixLen_static", f.lanPrefixLen)
			c.set(pg, "ip6lan0_guaAddr_static", f.lanAddr)
		}
		ra := strconv.FormatInt(60*f.raMinutes, 10)
		switch f.proto {
		case "autoconf":
			c.set(pg, "ip6wan_proto", "autoconf")
			c.set(pg, "ip6wan_DnsAuto", "0")
			c.set(pg, "ip6wan_staticDns", strings.Trim(f.dns[0]+"|"+f.dns[1], "|"))
			pools()
			c.set(pg, "ip6lan0_mode", f.lanMode)
			c.set(pg, "ip6lan0_radvd_lifetime", ra)
			lanStatic()
			if storedProto != "autoconf" {
				chain = append(chain, client.Write{Action: "wan_ipv6_auto_conf", Params: "modechange", Wait: 2 * time.Second})
			}
			chain = append(chain, client.Write{Action: "ipv6_restart", Params: r, Wait: 9 * time.Second})
		case "disable":
			pools()
			c.set(pg, "ip6lan0_mode", f.lanMode)
			c.set(pg, "ip6lan0_radvd_lifetime", ra)
			c.set(pg, "ip6wan_proto", "disable")
			c.set(pg, "ip6wan_DnsAuto", "1")
			c.set(pg, "ip6wan_staticDns", "")
			opt("ip6autoConfig", "0")
			chain = []client.Write{
				{Action: "wan_ipv6_none", Params: connFlag(f.on != storedOn), Wait: 5 * time.Second},
				{Action: "ipv6_addrclear", Wait: 5 * time.Second},
			}
		case "static":
			c.set(pg, "ip6wan_proto", "static")
			c.set(pg, "ip6wan_UserdefinedWanPrefix", f.assigned)
			c.set(pg, "ip6wan_staticAddr", f.wanAddr)
			addr, n, ok := connIPv6Prefix(f.wanAddr)
			if !ok {
				return nil, fmt.Errorf("the static WAN address %q isn't `addr/len`", f.wanAddr)
			}
			network, err := connIPv6Network(addr, n)
			if err != nil {
				return nil, err
			}
			opt("ip6wan_staticPrefix", network)
			c.set(pg, "ip6wan_staticGw", f.wanGw)
			c.set(pg, "ip6wan_DnsAuto", "0")
			opt("ip6autoConfig", "0")
			c.set(pg, "ip6wan_staticDns", f.dns[0]+"|"+f.dns[1])
			c.set(pg, "ip6lan0_mode", f.lanMode)
			lanStatic()
			pools()
			c.set(pg, "ip6lan0_radvd_lifetime", ra)
			chain = []client.Write{{Action: "ipv6_restart", Params: r, Wait: 9 * time.Second}}
		case "dhcpv6":
			c.set(pg, "ip6wan_proto", "dhcpv6")
			opt("ip6wan_dhcpIapd", "1")
			if f.dnsAuto == "0" {
				c.set(pg, "ip6wan_DnsAuto", "0")
				c.set(pg, "ip6wan_staticDns", f.dns[0]+"|"+f.dns[1])
			} else {
				c.set(pg, "ip6wan_DnsAuto", "1")
				c.set(pg, "ip6wan_staticDns", "")
			}
			opt("ip6autoConfig", "0")
			c.set(pg, "ip6lan0_mode", f.lanMode)
			c.set(pg, "ip6lan_subid0", f.subnet)
			opt("ip6lan_subid1", f.subnet)
			pools()
			c.set(pg, "ip6lan0_radvd_lifetime", ra)
			chain = []client.Write{{Action: "ipv6_restart", Params: r, Wait: 9 * time.Second}}
		default:
			return nil, fmt.Errorf("the router's IPv6 WAN mode %q isn't one this resource knows", f.proto)
		}
	}
	keys := c.list()
	for i := range chain {
		chain[i].Changes = slices.Clone(keys)
	}
	// The ping step.
	if f.allow != (p.value(pg, "ip6wantolan_ping") != "1") {
		pc := newChanges(p)
		pc.inverted(pg, "ip6wantolan_ping", types.BoolValue(f.allow))
		ping := append(slices.Clone(keys), pc.list()...)
		chain = append(chain, client.Write{Action: "ui_ping6_wan2lan", Changes: ping, Wait: 3 * time.Second})
	}
	return chain, nil
}

// ipv6FormOf fills the page's form from the plan, or from what the page would
// show for a value the plan leaves unknown (InitItemData, [7307@43768]).
func ipv6FormOf(p pages, plan *ipv6Model, planDNS []string, dnsKnown bool) (*ipv6Form, error) {
	pg := connIPv6Page
	stored := func(key string) string { return connString(p, pg, key).ValueString() }
	f := &ipv6Form{
		on:      p.value(pg, "ip6eb_all") == "1",
		allow:   p.value(pg, "ip6wantolan_ping") != "1",
		proto:   p.value(pg, "ip6wan_proto"),
		dnsAuto: p.value(pg, "ip6wan_DnsAuto"),
		lanMode: p.value(pg, "ip6lan0_mode"),
		subnet:  p.value(pg, "ip6lan_subid0"),
		poolS:   p.value(pg, "ip6d_lan0_poolS"), poolE: p.value(pg, "ip6d_lan0_poolE"),
		assigned:     stored("ip6wan_UserdefinedWanPrefix"),
		wanAddr:      stored("ip6wan_staticAddr"),
		wanGw:        stored("ip6wan_staticGw"),
		lanPrefix:    stored("ip6lan0_guaPrefix_static"),
		lanPrefixLen: stored("ip6lan0_guaPrefixLen_static"),
		lanAddr:      stored("ip6lan0_guaAddr_static"),
	}
	if connKnown(plan.Enabled) {
		f.on = plan.Enabled.ValueBool()
	}
	if connKnown(plan.AllowWANEchoRequests) {
		f.allow = plan.AllowWANEchoRequests.ValueBool()
	}
	storedProto := f.proto
	if connKnown(plan.WANMode) {
		f.proto = ipv6WANModes[plan.WANMode.ValueString()]
	}
	if connKnown(plan.DNSMode) {
		f.dnsAuto = ipv6DNSModes[plan.DNSMode.ValueString()]
	}
	if connKnown(plan.LANMode) {
		f.lanMode = ipv6LANModes[plan.LANMode.ValueString()]
	}
	f.subnet = connEffective(plan.SubnetID, f.subnet)
	f.poolS = connEffective(plan.LANPoolStart, f.poolS)
	f.poolE = connEffective(plan.LANPoolEnd, f.poolE)
	f.assigned = connEffective(plan.WANAssignedPrefix, f.assigned)
	f.wanAddr = connEffective(plan.WANAddress, f.wanAddr)
	f.wanGw = connEffective(plan.WANGateway, f.wanGw)
	f.lanAddr = connEffective(plan.LANAddress, f.lanAddr)
	if connKnown(plan.LANPrefix) {
		addr, n, ok := connIPv6Prefix(plan.LANPrefix.ValueString())
		if !ok {
			return nil, fmt.Errorf("the LAN prefix %q isn't `addr/len`", plan.LANPrefix.ValueString())
		}
		f.lanPrefix, f.lanPrefixLen = addr, strconv.Itoa(n)
	}
	minutes := func(v types.Int64, key string) (int64, error) {
		if connKnown(v) {
			return v.ValueInt64(), nil
		}
		m, err := ipv6Minutes(p, key)
		return m.ValueInt64(), err
	}
	var err error
	if f.lifetimeMinutes, err = minutes(plan.LANAddressLifetime, "ip6d_lan0_vdLifetime"); err != nil {
		return nil, err
	}
	if f.raMinutes, err = minutes(plan.RALifetime, "ip6lan0_radvd_lifetime"); err != nil {
		return nil, err
	}
	// The DNS fields: the plan's, else the stored pair, which the page clears
	// when the select moves to DHCPv6-PD from another mode ([7307@31698]).
	switch {
	case dnsKnown:
		copy(f.dns[:], planDNS)
	case f.proto == "dhcpv6" && storedProto != "dhcpv6":
	default:
		copy(f.dns[:], connSplitDNS(p.value(pg, "ip6wan_staticDns")))
	}

	// checkIfWAN6SettingIsChange ([7307@51046]).
	f.wanChanged = f.on != (p.value(pg, "ip6eb_all") == "1") || f.proto != storedProto ||
		f.proto == "dhcpv6" && f.dnsAuto != p.value(pg, "ip6wan_DnsAuto") ||
		f.proto == "static" && (p.value(pg, "ip6wan_staticAddr") != f.wanAddr || p.value(pg, "ip6wan_staticGw") != f.wanGw)
	// ip6lan0_prefix_changed ([7307@35631]): the subnet ID or LAN mode
	// changed, or the LAN prefix field's address differs from the stored one,
	// which outside the static modes is the delegated prefix as the page shows
	// it.
	f.lanPrefixChanged = f.subnet != p.value(pg, "ip6lan_subid0") || f.lanMode != p.value(pg, "ip6lan0_mode")
	if f.proto == "static" || f.proto == "autoconf" {
		f.lanPrefixChanged = f.lanPrefixChanged || f.lanPrefix != p.value(pg, "ip6lan0_guaPrefix_static")
	} else {
		shown := strings.ToLower(stored("ip6lan0_guaPrefix"))
		f.lanPrefixChanged = f.lanPrefixChanged || shown != p.value(pg, "ip6lan0_guaPrefix")
	}
	if f.proto == "static" && f.wanAddr != "" {
		if _, _, ok := connIPv6Prefix(f.wanAddr); !ok {
			return nil, fmt.Errorf("the static WAN address %q isn't `addr/len`", f.wanAddr)
		}
	}
	if f.lanMode == "0" {
		if err := ipv6CheckPool(f.poolS, f.poolE); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// ipv6StatusPrefix is a prefix the IPv6 page reports, from its address and
// length keys, as addr/len with its host bits cleared: null when the router
// reports none ("", "0" or "::").
func ipv6StatusPrefix(p pages, addrKey, lenKey string) types.String {
	addr := strings.TrimSpace(p.value(connIPv6Page, addrKey))
	length := strings.TrimSpace(p.value(connIPv6Page, lenKey))
	if addr == "" || addr == "0" || length == "" || length == "0" {
		return types.StringNull()
	}
	prefix, err := netip.ParsePrefix(addr + "/" + length)
	if err != nil || prefix.Addr().IsUnspecified() {
		return types.StringNull()
	}
	return types.StringValue(prefix.Masked().String())
}
