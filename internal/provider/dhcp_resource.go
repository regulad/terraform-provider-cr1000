// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The DHCP Settings page (Network Settings > IPv4 Address Distribution >
// DHCP Settings, chunks 4683 and 3706) edits cgi_ip_distribution.js's
// dhcp_enable0, which its save writes to dhcp_enable0 to dhcp_enable3
// together, dhcp_start_ip, dhcp_end_ip, dhcp_wins_server and
// dhcp_lease_time, and saves them with no action, waiting 5 s (save_settings,
// spec 7.3). With wan_br_enable "1" the save turns the server off whatever
// the select says. The page writes the pool and lease time only when turning
// the server on, as it hides them otherwise; this resource writes whichever
// of them the plan changes, so that a configuration can set them either way.
const ipDistributionPage = "ip_distribution"

// dhcpEnableKeys are the keys the save writes the select to.
var dhcpEnableKeys = []string{"dhcp_enable0", "dhcp_enable1", "dhcp_enable2", "dhcp_enable3"}

type dhcpModel struct {
	ID           types.String `tfsdk:"id"`
	Enabled      types.Bool   `tfsdk:"enabled"`
	StartAddress types.String `tfsdk:"start_address"`
	EndAddress   types.String `tfsdk:"end_address"`
	WINSServer   types.String `tfsdk:"wins_server"`
	LeaseMinutes types.Int64  `tfsdk:"lease_minutes"`
}

// poolAddress is the check of a pool end: an IPv4 address whose last octet
// is 1 to 254 (examine_dhcp_settings, 3706.42982aca.js@11361).
var poolAddress = ipv4Check("an IPv4 address whose last octet is 1 to 254", func(a netip.Addr) error {
	if d := lastOctet(a); d < 1 || d > 254 {
		return fmt.Errorf("%s: the last octet must be 1 to 254", a)
	}
	return nil
})

// checkPool is examine_dhcp_settings's checks of the pool's ends together.
func checkPool(start, end netip.Addr) error {
	s, e := start.As4(), end.As4()
	if s[3] > 99 && e[3] < 151 {
		return errors.New("the page refuses a pool whose start's last octet is above 99 and end's below 151: " +
			"addresses ending in 100 to 150 are used for Fios TV")
	}
	for i := range 4 {
		if s[i] > e[i] {
			return errors.New("the start address is greater than the end address")
		}
	}
	for i := range 3 {
		if s[i] != e[i] {
			return errors.New("the pool must not hold more than 256 addresses: the start and end addresses must share their first three octets")
		}
	}
	return nil
}

// checkPoolInLAN is examine_dhcp_settings's checks of the pool against the
// LAN: the router's own address outside it, both ends inside lan_ip/lan_mask.
// The page raises the start's error only with the end's (spec 7.2); this
// resource checks each.
func checkPoolInLAN(p pages, start, end netip.Addr) error {
	if lan, err := parseIPv4(p.value(ipDistributionPage, "lan_ip")); err == nil && !lan.Less(start) && !end.Less(lan) {
		return fmt.Errorf("the router's own address, %s, must not be in the pool", lan)
	}
	for _, a := range []netip.Addr{start, end} {
		if !inLAN(p, ipDistributionPage, a) {
			return fmt.Errorf("%s is outside the LAN, %s/%s", a, p.value(ipDistributionPage, "lan_ip"), p.value(ipDistributionPage, "lan_mask"))
		}
	}
	return nil
}

// NewDHCPResource returns `cr1000_dhcp`.
func NewDHCPResource() resource.Resource {
	return &singleton[dhcpModel]{
		name:  "dhcp",
		what:  "the DHCP server settings",
		pages: []string{ipDistributionPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's IPv4 DHCP server, as Network Settings > IPv4 Address Distribution > DHCP " +
				"Settings sets it. The router has one: creating this resource adopts its settings, and destroying it " +
				"changes nothing. Its reservations belong to `cr1000_dhcp_reservations`.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"enabled": storedBool("Whether the DHCP server is on (`dhcp_enable0`, written to `dhcp_enable0` to " +
					"`dhcp_enable3` together, as the page does). It can't be turned on while the router's WAN bridge " +
					"(`wan_br_enable`) is on."),
				"start_address": storedString("The pool's first address (`dhcp_start_ip`): inside the LAN, with a last "+
					"octet of 1 to 254, and in the same /24 as the last address.", poolAddress),
				"end_address": storedString("The pool's last address (`dhcp_end_ip`): inside the LAN, with a last octet "+
					"of 1 to 254, and not before the first. The page refuses a pool starting above .99 and ending "+
					"below .151, which Fios TV uses, and one holding the router's own address.", poolAddress),
				"wins_server": storedString("The WINS server handed out (`dhcp_wins_server`), or `0.0.0.0` for none.",
					ipv4Check("an IPv4 address", nil)),
				"lease_minutes": storedInt64("The lease time in minutes (`dhcp_lease_time`): 1 to 43200.",
					int64validator.Between(1, 43200)),
			},
		},
		validate: func(config *dhcpModel, diags *diag.Diagnostics) {
			if config.StartAddress.IsNull() || config.StartAddress.IsUnknown() || config.EndAddress.IsNull() || config.EndAddress.IsUnknown() {
				return
			}
			start, err1 := parseIPv4(config.StartAddress.ValueString())
			end, err2 := parseIPv4(config.EndAddress.ValueString())
			if err1 != nil || err2 != nil {
				return // The attributes' validators say why.
			}
			if err := checkPool(start, end); err != nil {
				diags.AddAttributeError(path.Root("end_address"), "Invalid DHCP pool", err.Error())
			}
		},
		read: func(p pages, prior *dhcpModel) (*dhcpModel, error) {
			lease, err := p.int64Value(ipDistributionPage, "dhcp_lease_time")
			if err != nil {
				return nil, err
			}
			return &dhcpModel{
				ID:           keepID(prior.ID),
				Enabled:      p.flagValue(ipDistributionPage, "dhcp_enable0"),
				StartAddress: p.stringValue(ipDistributionPage, "dhcp_start_ip"),
				EndAddress:   p.stringValue(ipDistributionPage, "dhcp_end_ip"),
				WINSServer:   p.stringValue(ipDistributionPage, "dhcp_wins_server"),
				LeaseMinutes: lease,
			}, nil
		},
		writes: func(p pages, plan, _, _ *dhcpModel) ([]client.Write, error) {
			c := newChanges(p)
			if v := plan.Enabled; !v.IsNull() && !v.IsUnknown() {
				for i, k := range dhcpEnableKeys {
					// The second to fourth are written where the page has them.
					if i == 0 || p.has(ipDistributionPage, k) {
						c.flag(ipDistributionPage, k, v)
					}
				}
				if v.ValueBool() && c.changed("dhcp_enable0") && p.value(ipDistributionPage, "wan_br_enable") == "1" {
					return nil, errors.New("the router's WAN bridge (wan_br_enable) is on, under which the page turns the DHCP server off")
				}
			}
			c.str(ipDistributionPage, "dhcp_start_ip", plan.StartAddress)
			c.str(ipDistributionPage, "dhcp_end_ip", plan.EndAddress)
			c.str(ipDistributionPage, "dhcp_wins_server", plan.WINSServer)
			c.int64(ipDistributionPage, "dhcp_lease_time", plan.LeaseMinutes)
			if c.empty() {
				return nil, nil
			}
			if c.changed("dhcp_start_ip", "dhcp_end_ip") {
				start, err := parseIPv4(plan.StartAddress.ValueString())
				if err != nil {
					return nil, fmt.Errorf("the pool's start: %w", err)
				}
				end, err := parseIPv4(plan.EndAddress.ValueString())
				if err != nil {
					return nil, fmt.Errorf("the pool's end: %w", err)
				}
				if err := checkPool(start, end); err != nil {
					return nil, err
				}
				if err := checkPoolInLAN(p, start, end); err != nil {
					return nil, err
				}
			}
			return []client.Write{{Changes: c.list(), Wait: 5 * time.Second}}, nil
		},
	}
}
