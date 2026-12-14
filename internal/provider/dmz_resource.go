// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The DMZ Host page (Security & Firewall > DMZ Host, chunks 4683 and 6563)
// edits cgi_dmz.js's firewall_dmz_enable, firewall_dmz_ip,
// firewall_dmz6_enable and firewall_dmz6_mac, and saves all four with action
// ui_firewall, waiting 5 s (saveDmz, 6563@8682). It clears a host's address
// when its DMZ is off, so an address is set only with its DMZ on. Before
// saving, it checks an IPv4 host against cgi_dmz.js's lan_ip and lan_mask
// (saveButton, 6563@6322): not the router's own address, in its subnet, and
// neither the network nor the broadcast address. It shows the IPv6 DMZ only
// while IPv6 is on (ip6eb_all "1"), and offers as IPv6 hosts the devices of
// owl's device list, by MAC.
const dmzPage = "dmz"

type dmzModel struct {
	ID          types.String `tfsdk:"id"`
	IPv4Enabled types.Bool   `tfsdk:"ipv4_enabled"`
	IPv4Host    types.String `tfsdk:"ipv4_host"`
	IPv6Enabled types.Bool   `tfsdk:"ipv6_enabled"`
	IPv6HostMAC types.String `tfsdk:"ipv6_host_mac"`
}

// NewDMZResource returns `cr1000_dmz`.
func NewDMZResource() resource.Resource {
	return &singleton[dmzModel]{
		name:  "dmz",
		what:  "the DMZ host",
		pages: []string{dmzPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's DMZ hosts, as Security & Firewall > DMZ Host sets them: a LAN host " +
				"for each IP family that gets the inbound traffic no other rule takes. Turning a DMZ off clears its " +
				"host, as the page does. The router has one: creating this resource adopts its settings, and " +
				"destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"ipv4_enabled": storedBool("Whether the IPv4 DMZ is on (`firewall_dmz_enable`). Turning it off " +
					"clears `ipv4_host`."),
				"ipv4_host": storedString("The IPv4 DMZ host's address (`firewall_dmz_ip`), null while the IPv4 "+
					"DMZ is off. Set it only with `ipv4_enabled = true`. It must be in the router's LAN subnet, and be "+
					"neither the router's own address nor the subnet's network or broadcast address.", fwIPv4Validator()),
				"ipv6_enabled": storedBool("Whether the IPv6 DMZ is on (`firewall_dmz6_enable`). Turning it off " +
					"clears `ipv6_host_mac`. The page shows it only while IPv6 is on."),
				"ipv6_host_mac": storedString("The IPv6 DMZ host, by its MAC address in lower case, as the router's "+
					"device list gives it (`firewall_dmz6_mac`), null while the IPv6 DMZ is off. Set it only with "+
					"`ipv6_enabled = true`.", stringvalidator.RegexMatches(fwMACLower, "must be a MAC address in lower case, as aa:bb:cc:dd:ee:ff")),
			},
		},
		validate: func(config *dmzModel, diags *diag.Diagnostics) {
			dmzValidateFamily(config.IPv4Enabled, config.IPv4Host, "ipv4_enabled", "ipv4_host", diags)
			dmzValidateFamily(config.IPv6Enabled, config.IPv6HostMAC, "ipv6_enabled", "ipv6_host_mac", diags)
		},
		modifyPlan: func(plan, _ *dmzModel) {
			// Off clears the host, as the page does.
			if fwKnown(plan.IPv4Enabled) && !plan.IPv4Enabled.ValueBool() {
				plan.IPv4Host = types.StringNull()
			}
			if fwKnown(plan.IPv6Enabled) && !plan.IPv6Enabled.ValueBool() {
				plan.IPv6HostMAC = types.StringNull()
			}
		},
		read: func(p pages, prior *dmzModel) (*dmzModel, error) {
			return &dmzModel{
				ID:          keepID(prior.ID),
				IPv4Enabled: p.flagValue(dmzPage, "firewall_dmz_enable"),
				IPv4Host:    dmzHost(p, "firewall_dmz_ip"),
				IPv6Enabled: p.flagValue(dmzPage, "firewall_dmz6_enable"),
				IPv6HostMAC: dmzHost(p, "firewall_dmz6_mac"),
			}, nil
		},
		writes: func(p pages, plan, _, _ *dmzModel) ([]client.Write, error) {
			c := newChanges(p)
			if err := dmzFamily(c, plan.IPv4Enabled, plan.IPv4Host, "firewall_dmz_enable", "firewall_dmz_ip", "ipv4_host"); err != nil {
				return nil, err
			}
			if err := dmzFamily(c, plan.IPv6Enabled, plan.IPv6HostMAC, "firewall_dmz6_enable", "firewall_dmz6_mac", "ipv6_host_mac"); err != nil {
				return nil, err
			}
			if c.empty() {
				return nil, nil
			}
			if plan.IPv4Enabled.ValueBool() && c.changed("firewall_dmz_enable", "firewall_dmz_ip") {
				if err := dmzCheckLAN(p, plan.IPv4Host.ValueString()); err != nil {
					return nil, err
				}
			}
			return []client.Write{{Action: "ui_firewall", Changes: c.list(), Wait: 5 * time.Second}}, nil
		},
	}
}

// dmzHost reads a host key, null when empty, as the page keeps it while its
// DMZ is off.
func dmzHost(p pages, key string) types.String {
	v := p.stringValue(dmzPage, key)
	if fwKnown(v) && v.ValueString() == "" {
		return types.StringNull()
	}
	return v
}

// dmzValidateFamily requires a host with its DMZ on, and its DMZ on with a
// host.
func dmzValidateFamily(enabled types.Bool, host types.String, enabledAttr, hostAttr string, diags *diag.Diagnostics) {
	switch {
	case fwKnown(host) && !enabled.IsUnknown() && !enabled.ValueBool():
		diags.AddAttributeError(path.Root(hostAttr), "A DMZ host needs its DMZ on",
			fmt.Sprintf("Set %s only with %s = true: the router keeps no host while the DMZ is off.", hostAttr, enabledAttr))
	case fwKnown(enabled) && enabled.ValueBool() && host.IsNull():
		diags.AddAttributeError(path.Root(hostAttr), "A DMZ needs its host",
			fmt.Sprintf("With %s = true, set %s.", enabledAttr, hostAttr))
	}
}

// dmzFamily sets one family's keys as saveDmz does: its flag, and its host
// when on or "" when off.
func dmzFamily(c *changeSet, enabled types.Bool, host types.String, enabledKey, hostKey, hostAttr string) error {
	if !fwKnown(enabled) {
		return nil
	}
	c.flag(dmzPage, enabledKey, enabled)
	if !enabled.ValueBool() {
		c.set(dmzPage, hostKey, "")
		return nil
	}
	if !fwKnown(host) || host.ValueString() == "" {
		return fmt.Errorf("the DMZ is to be on without a host: set %s", hostAttr)
	}
	c.set(dmzPage, hostKey, host.ValueString())
	return nil
}

// dmzCheckLAN checks an IPv4 host against the router's LAN as the page does.
func dmzCheckLAN(p pages, host string) error {
	addr, ok := fwParseIPv4(host)
	if !ok {
		return fmt.Errorf("ipv4_host %q is not an IPv4 address", host)
	}
	lan, okLAN := fwParseIPv4(p.value(dmzPage, "lan_ip"))
	mask, okMask := fwParseIPv4(p.value(dmzPage, "lan_mask"))
	if !okLAN || !okMask {
		return nil // Nothing to check against, as on a page without them.
	}
	bits := 0
	for _, b := range mask.As4() {
		for ; b&0x80 != 0; b <<= 1 {
			bits++
		}
	}
	prefix := netip.PrefixFrom(lan, bits).Masked()
	a := addr.As4()
	m := mask.As4()
	var broadcast [4]byte
	for i := range broadcast {
		broadcast[i] = a[i] | ^m[i]
	}
	switch {
	case addr == lan:
		return fmt.Errorf("ipv4_host %s is the router's own address, which can't be the DMZ host", host)
	case !prefix.Contains(addr):
		return fmt.Errorf("ipv4_host %s is not in the router's LAN subnet, %s", host, prefix)
	case addr == prefix.Addr():
		return fmt.Errorf("ipv4_host %s is the LAN subnet's network address", host)
	case addr == netip.AddrFrom4(broadcast):
		return fmt.Errorf("ipv4_host %s is the LAN subnet's broadcast address", host)
	}
	return nil
}
