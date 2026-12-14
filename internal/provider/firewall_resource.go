// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Two pages, one write each:
//
//   - General (Security & Firewall > General, chunk 9362) edits
//     cgi_firewall_general.js's firewall_ipv4_level, firewall_ipv6_level and
//     firewall_allow_stb, and saves them with no action, waiting 5 s
//     (saveButton, 9362@16334). It shows the IPv6 levels only while IPv6 is on
//     (ip6eb_all "1", 9362@16259), but saves the key either way.
//   - SIP ALG (Security & Firewall > SIP ALG, chunk 822) edits cgi_sipalg.js's
//     firewall_sip_enable, and saves it with no action, waiting 3 s
//     (822@3888).
const (
	firewallGeneralPage = "firewall_general"
	firewallSIPALGPage  = "sipalg"
)

// firewallLevels are the General page's radios: High, Normal and Low
// Security.
var firewallLevels = map[string]string{"high": "2", "normal": "1", "low": "0"}

type firewallModel struct {
	ID                       types.String `tfsdk:"id"`
	IPv4SecurityLevel        types.String `tfsdk:"ipv4_security_level"`
	IPv6SecurityLevel        types.String `tfsdk:"ipv6_security_level"`
	OutboundSetTopBoxTraffic types.Bool   `tfsdk:"outbound_set_top_box_traffic"`
	SIPALG                   types.Bool   `tfsdk:"sip_alg"`
}

// NewFirewallResource returns `cr1000_firewall`.
func NewFirewallResource() resource.Resource {
	levels := quoted(enumNames(firewallLevels))
	return &singleton[firewallModel]{
		name:  "firewall",
		what:  "the firewall settings",
		pages: []string{firewallGeneralPage, firewallSIPALGPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's firewall, as Security & Firewall > General and > SIP ALG set it. " +
				"The router has one: creating this resource adopts its settings, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"ipv4_security_level": storedString("The IPv4 security level (`firewall_ipv4_level`): "+levels+". "+
					"High allows no inbound traffic and only DHCP, DNS, IMAP, SMTP, POP3, HTTPS, HTTP, FTP and Telnet "+
					"outbound; normal allows no inbound and all outbound; low allows both. Remote administration "+
					"overrides the inbound policy.", stringvalidator.OneOf(enumNames(firewallLevels)...)),
				"ipv6_security_level": storedString("The IPv6 security level (`firewall_ipv6_level`), as for IPv4: "+
					levels+". The page shows it only while IPv6 is on.", stringvalidator.OneOf(enumNames(firewallLevels)...)),
				"outbound_set_top_box_traffic": storedBool("Whether outbound set-top box traffic is allowed " +
					"(`firewall_allow_stb`). The page shows the switch under the IPv4 High Security level."),
				"sip_alg": storedBool("Whether the SIP application-level gateway is on (`firewall_sip_enable`)."),
			},
		},
		read: func(p pages, prior *firewallModel) (*firewallModel, error) {
			return &firewallModel{
				ID:                       keepID(prior.ID),
				IPv4SecurityLevel:        p.enumValue(firewallGeneralPage, "firewall_ipv4_level", firewallLevels),
				IPv6SecurityLevel:        p.enumValue(firewallGeneralPage, "firewall_ipv6_level", firewallLevels),
				OutboundSetTopBoxTraffic: p.flagValue(firewallGeneralPage, "firewall_allow_stb"),
				SIPALG:                   p.flagValue(firewallSIPALGPage, "firewall_sip_enable"),
			}, nil
		},
		writes: func(p pages, plan, _, _ *firewallModel) ([]client.Write, error) {
			var ws []client.Write
			c := newChanges(p)
			c.enum(firewallGeneralPage, "firewall_ipv4_level", plan.IPv4SecurityLevel, firewallLevels)
			c.enum(firewallGeneralPage, "firewall_ipv6_level", plan.IPv6SecurityLevel, firewallLevels)
			c.flag(firewallGeneralPage, "firewall_allow_stb", plan.OutboundSetTopBoxTraffic)
			if !c.empty() {
				ws = append(ws, client.Write{Changes: c.list(), Wait: 5 * time.Second})
			}
			c.flag(firewallSIPALGPage, "firewall_sip_enable", plan.SIPALG)
			if !c.empty() {
				ws = append(ws, client.Write{Changes: c.list(), Wait: 3 * time.Second})
			}
			return ws, nil
		},
	}
}
