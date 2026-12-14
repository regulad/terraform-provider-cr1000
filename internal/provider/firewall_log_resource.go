// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Firewall Log's settings (the log page /#/adv/monitoring/log/firewall,
// its Settings button, chunk 6372, component FirewallLogSetting at
// 6372@23658) edit
// cgi_log.js's 16 log_* boxes, and save them with no action, waiting 5 s
// (6372@26355). The page writes the numbers 1 and 0, which reach the form as
// "1" and "0". The other logs have no settings; remote syslog is System
// Settings'.
const firewallLogPage = "log"

type firewallLogModel struct {
	ID                           types.String `tfsdk:"id"`
	AcceptedIncoming             types.Bool   `tfsdk:"accepted_incoming"`
	AcceptedOutgoing             types.Bool   `tfsdk:"accepted_outgoing"`
	BlockedAll                   types.Bool   `tfsdk:"blocked_all"`
	BlockedWinNuke               types.Bool   `tfsdk:"blocked_winnuke"`
	BlockedMulticastBroadcast    types.Bool   `tfsdk:"blocked_multicast_broadcast"`
	BlockedEchoChargen           types.Bool   `tfsdk:"blocked_echo_chargen"`
	BlockedDefragmentationError  types.Bool   `tfsdk:"blocked_defragmentation_error"`
	BlockedICMPRedirect          types.Bool   `tfsdk:"blocked_icmp_redirect"`
	BlockedICMPMulticast         types.Bool   `tfsdk:"blocked_icmp_multicast"`
	BlockedFragments             types.Bool   `tfsdk:"blocked_fragments"`
	BlockedIllegalOptions        types.Bool   `tfsdk:"blocked_illegal_options"`
	BlockedICMPFlood             types.Bool   `tfsdk:"blocked_icmp_flood"`
	BlockedSYNFlood              types.Bool   `tfsdk:"blocked_syn_flood"`
	BlockedUDPFlood              types.Bool   `tfsdk:"blocked_udp_flood"`
	RemoteAdministrationAttempts types.Bool   `tfsdk:"remote_administration_attempts"`
	ConnectionStates             types.Bool   `tfsdk:"connection_states"`
}

// firewallLogFlag is one of the page's boxes: its attribute, its key, its
// label on the page, and its field in a model.
type firewallLogFlag struct {
	attr, key, label string
	field            *types.Bool
}

// flags are m's boxes, in the page's order.
func (m *firewallLogModel) flags() []firewallLogFlag {
	return []firewallLogFlag{
		{"accepted_incoming", "log_in", "Accepted Events: Accept incoming connections", &m.AcceptedIncoming},
		{"accepted_outgoing", "log_out", "Accepted Events: Accept outgoing connections", &m.AcceptedOutgoing},
		{"blocked_all", "log_all", "Blocked Events: All blocked connection attempts", &m.BlockedAll},
		{"blocked_winnuke", "log_winnuke", "Blocked Events: WinNuke", &m.BlockedWinNuke},
		{"blocked_multicast_broadcast", "log_mcast_bcast", "Blocked Events: Multicast/Broadcast", &m.BlockedMulticastBroadcast},
		{"blocked_echo_chargen", "log_echo_chargen", "Blocked Events: Echo Chargen", &m.BlockedEchoChargen},
		{"blocked_defragmentation_error", "log_defrag_error", "Blocked Events: Defragmentation Error", &m.BlockedDefragmentationError},
		{"blocked_icmp_redirect", "log_icmp_redirect", "Blocked Events: ICMP Redirect", &m.BlockedICMPRedirect},
		{"blocked_icmp_multicast", "log_icmp_mcst", "Blocked Events: ICMP Multicast", &m.BlockedICMPMulticast},
		{"blocked_fragments", "log_block_frag", "Blocked Events: Blocked fragments", &m.BlockedFragments},
		{"blocked_illegal_options", "log_illegal_packet", "Blocked Events: Packet Illegal Options", &m.BlockedIllegalOptions},
		{"blocked_icmp_flood", "log_icmp_flood", "Blocked Events: ICMP Flood", &m.BlockedICMPFlood},
		{"blocked_syn_flood", "log_syn", "Blocked Events: SYN Flood", &m.BlockedSYNFlood},
		{"blocked_udp_flood", "log_udp_flood", "Blocked Events: UDP Flood", &m.BlockedUDPFlood},
		{"remote_administration_attempts", "log_remote_admin", "Other Events: Remote administration attempts", &m.RemoteAdministrationAttempts},
		{"connection_states", "log_conn_state", "Other Events: Connection states", &m.ConnectionStates},
	}
}

// NewFirewallLogResource returns `cr1000_firewall_log`.
func NewFirewallLogResource() resource.Resource {
	attrs := map[string]schema.Attribute{"id": idAttribute()}
	for _, f := range new(firewallLogModel).flags() {
		attrs[f.attr] = storedBool("Whether the firewall log records " + f.label + " (`" + f.key + "`).")
	}
	return &singleton[firewallLogModel]{
		name:  "firewall_log",
		what:  "the firewall log settings",
		pages: []string{firewallLogPage},
		schema: schema.Schema{
			MarkdownDescription: "What the router's firewall log records, as the Firewall Log page's Settings set " +
				"it. The log itself is not configuration. The router " +
				"has one: creating this resource adopts its settings, and destroying it changes nothing.",
			Attributes: attrs,
		},
		read: func(p pages, prior *firewallLogModel) (*firewallLogModel, error) {
			out := &firewallLogModel{ID: keepID(prior.ID)}
			for _, f := range out.flags() {
				*f.field = p.flagValue(firewallLogPage, f.key)
			}
			return out, nil
		},
		writes: func(p pages, plan, _, _ *firewallLogModel) ([]client.Write, error) {
			c := newChanges(p)
			for _, f := range plan.flags() {
				c.flag(firewallLogPage, f.key, *f.field)
			}
			if c.empty() {
				return nil, nil
			}
			return []client.Write{{Changes: c.list(), Wait: 5 * time.Second}}, nil
		},
	}
}
