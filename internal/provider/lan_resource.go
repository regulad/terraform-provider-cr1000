// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/binary"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Network (Home/Office) Settings page (Network Settings > Network
// Connections > Network (Home/Office) Settings, chunks 4683 and 3333) edits
// cgi_net_connections.js's lan_ip, lan_mask0, dhcp_mtu_enable, dhcp_mtu and
// wan_br_enable, and saves them in one request with action
// ui_verizon_network_settings and action_params net_para, waiting 8 s, or 10 s
// when the LAN address changes (click_save_change, [3333@53071]; save_settings,
// [3333@55628]). The page's DHCP fields are `cr1000_dhcp`'s, and its static
// routes `cr1000_routing`'s; this resource writes their keys only where the page
// writes them alongside its own: the DHCP server off when bridge mode turns
// on.

type lanModel struct {
	ID         types.String `tfsdk:"id"`
	IPAddress  types.String `tfsdk:"ip_address"`
	SubnetMask types.String `tfsdk:"subnet_mask"`
	MTUMode    types.String `tfsdk:"mtu_mode"`
	MTU        types.Int64  `tfsdk:"mtu"`
	BridgeMode types.Bool   `tfsdk:"bridge_mode"`
}

// NewLANResource returns `cr1000_lan`.
func NewLANResource() resource.Resource {
	attrs := map[string]schema.Attribute{
		"id": idAttribute(),
		"ip_address": storedString("The router's LAN address (`lan_ip`), where its web interface is reached. Saving it "+
			"also writes `dhcp_ip` and the DHCP option 60 range, `dhcp_opt60_src_0_0` and `dhcp_opt60_dst_0_0` (the "+
			"address with a last octet of 100 and 150), as the page does. Its last octet can't be 0 or 255, and it can't "+
			"lie in the DHCP pool or in the subnets of the router's other pools (`lan_ip1`, `lan_ip2`). Changing it moves "+
			"the web interface to the new address: the provider's `url` has to follow, and applying fails when it reads the "+
			"router back at the old one. The DHCP pool, which `cr1000_dhcp` sets, doesn't move with it.",
			connCheck{what: "a dotted IPv4 address whose last octet isn't 0 or 255", ok: func(s string) bool {
				a, ok := connIPv4(s)
				return ok && a.As4()[3] != 0 && a.As4()[3] != 255
			}}),
		"subnet_mask": storedString("The LAN's subnet mask (`lan_mask0`, also written to `dhcp_mask`), from 255.0.0.0 to "+
			"255.255.255.252.", connMaskValidator(30)),
		"bridge_mode": storedBool("Whether the router bridges its WAN port into the LAN (`wan_br_enable`) and stops " +
			"routing. Turning it on also sets `wan_disable` (the WAN gets no IPv4 address), turns IPv6 off " +
			"(`ip6eb_all`), adds the WAN interface to the LAN bridge (`net_ifname`), turns the DHCP server off " +
			"(`dhcp_enable0` to `dhcp_enable3`), and moves IGMP and MLD proxying off the WAN (`igmp_proxy`, " +
			"`igmp_mcast`, `mld_proxy`, `mld_snooping`, `mld_mcast`). Turning it off undoes each of those but the DHCP " +
			"server, which stays off until `cr1000_dhcp` turns it on, and sets IGMP and MLD proxying to the WAN. The " +
			"page requests no reboot."),
	}
	connMTUAttributes(attrs, "dhcp")
	return &singleton[lanModel]{
		name:  "lan",
		what:  "the LAN settings",
		pages: []string{connPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's LAN address, subnet mask, MTU and bridge mode, as Network Settings > " +
				"Network Connections > Network (Home/Office) Settings sets them. The router has one: creating this " +
				"resource adopts its settings, and destroying it changes nothing.",
			Attributes: attrs,
		},
		read: func(p pages, prior *lanModel) (*lanModel, error) {
			mode, mtu, err := connReadMTU(p, "dhcp")
			if err != nil {
				return nil, err
			}
			return &lanModel{
				ID:         keepID(prior.ID),
				IPAddress:  p.stringValue(connPage, "lan_ip"),
				SubnetMask: p.stringValue(connPage, "lan_mask0"),
				MTUMode:    mode,
				MTU:        mtu,
				BridgeMode: p.flagValue(connPage, "wan_br_enable"),
			}, nil
		},
		validate: func(config *lanModel, diags *diag.Diagnostics) {
			connValidateMTU(config.MTUMode, config.MTU, diags)
		},
		modifyPlan: func(plan, state *lanModel) {
			if connLeft(plan.MTUMode, connStateString(state, func(m *lanModel) types.String { return m.MTUMode }), "manual") {
				plan.MTU = types.Int64Null()
			}
		},
		writes: lanWrites,
	}
}

func lanWrites(p pages, plan, _, _ *lanModel) ([]client.Write, error) {
	c := newChanges(p)
	c.str(connPage, "lan_ip", plan.IPAddress)
	c.str(connPage, "lan_mask0", plan.SubnetMask)
	ipChanged, maskChanged := c.changed("lan_ip"), c.changed("lan_mask0")
	bridgeChanged := connKnown(plan.BridgeMode) && connFlag(plan.BridgeMode.ValueBool()) != p.value(connPage, "wan_br_enable")
	if err := connWriteMTU(c, p, "dhcp", plan.MTUMode, plan.MTU); err != nil {
		return nil, err
	}
	if c.empty() && !bridgeChanged {
		return nil, nil
	}
	if ipChanged {
		if err := lanCheckAddress(p, plan.IPAddress.ValueString()); err != nil {
			return nil, err
		}
	}

	// save_settings sets the address and mask with their DHCP copies at every
	// save; only those that differ are sent.
	ip := connEffective(plan.IPAddress, p.value(connPage, "lan_ip"))
	mask := connEffective(plan.SubnetMask, p.value(connPage, "lan_mask0"))
	if octets := strings.Split(ip, "."); len(octets) == 4 {
		connSetIfPresent(c, p, connPage, "dhcp_ip", ip)
		octets[3] = "100"
		connSetIfPresent(c, p, connPage, "dhcp_opt60_src_0_0", strings.Join(octets, "."))
		octets[3] = "150"
		connSetIfPresent(c, p, connPage, "dhcp_opt60_dst_0_0", strings.Join(octets, "."))
	}
	if mask != "" {
		connSetIfPresent(c, p, connPage, "dhcp_mask", mask)
	}

	bridge := p.value(connPage, "wan_br_enable") == "1"
	if connKnown(plan.BridgeMode) {
		bridge = plan.BridgeMode.ValueBool()
	}
	if bridgeChanged {
		// The bridge set ([3333@58098]).
		lanIf, wanIf := p.value(connPage, "lan_br_ifname"), p.value(connPage, "wan_all_ifname")
		set := func(key, v string) { connSetIfPresent(c, p, connPage, key, v) }
		c.set(connPage, "wan_br_enable", connFlag(bridge))
		if bridge {
			set("wan_disable", "1")
			set("ip6eb_all", "0")
			set("net_ifname", lanIf+" "+wanIf)
			for i := range 4 {
				set(fmt.Sprintf("dhcp_enable%d", i), "0")
			}
			set("igmp_proxy", "")
			set("igmp_mcast", wanIf)
			set("mld_proxy", "")
			set("mld_snooping", "lan")
			set("mld_mcast", wanIf)
		} else {
			set("wan_disable", "0")
			set("ip6eb_all", "1")
			set("net_ifname", lanIf)
			set("igmp_proxy", "wan")
			set("igmp_mcast", "wan")
			set("mld_proxy", "wan6")
			set("mld_snooping", "lan")
			set("mld_mcast", "wan6")
		}
	}

	// net_para ([3333@51518]): the bridge changed; anything but the MTU
	// changed; bridge mode is on.
	netPara := connFlag(bridgeChanged) + connFlag(bridgeChanged || ipChanged || maskChanged) + connFlag(bridge)
	wait := 8 * time.Second
	if ipChanged {
		wait = 10 * time.Second
	}
	return []client.Write{{Action: "ui_verizon_network_settings", Params: netPara, Changes: c.list(), Wait: wait}}, nil
}

// lanCheckAddress mirrors examine_Network_setting_data's checks of a new LAN
// address against the router's other settings ([3333@44258]): outside the DHCP
// pool, and not in the subnets of the pools lan_ip1 and lan_ip2, which the
// page tests as the address containing their first three octets. A pool key
// the page lacks is skipped; the page would test "." and refuse every address.
func lanCheckAddress(p pages, ip string) error {
	for _, key := range []string{"lan_ip1", "lan_ip2"} {
		other := p.value(connPage, key)
		if other == "" {
			continue
		}
		octets := strings.SplitN(other, ".", 4)
		if len(octets) > 3 {
			octets = octets[:3]
		}
		if strings.Contains(ip, strings.Join(octets, ".")+".") {
			return fmt.Errorf("the LAN address %s is in the subnet of the router's pool %s (%s)", ip, other, key)
		}
	}
	a, ok1 := connIPv4(ip)
	start, ok2 := connIPv4(p.value(connPage, "dhcp_start_ip"))
	end, ok3 := connIPv4(p.value(connPage, "dhcp_end_ip"))
	if ok1 && ok2 && ok3 {
		n := func(x [4]byte) uint32 { return binary.BigEndian.Uint32(x[:]) }
		if n(a.As4()) >= n(start.As4()) && n(a.As4()) <= n(end.As4()) {
			return fmt.Errorf("the LAN address %s is in the DHCP pool %s to %s: move the pool with `cr1000_dhcp` first",
				ip, start, end)
		}
	}
	return nil
}
