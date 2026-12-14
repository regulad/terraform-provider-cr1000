// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Two pages set the router's Ethernet ports:
//
//   - Ethernet Settings (Network Settings > Network Connections > Ethernet
//     Settings, chunk 4994) edits cgi_net_connections.js's eth_mtu_enable and
//     eth_mtu, and saves them with action ui_mtu_settings, waiting 3 s
//     (SaveSettings, [4994@9623]).
//   - Port Configuration (Network Settings > Port Configuration, chunk 9946)
//     edits cgi_port_conf.js's eth_port_speed<n>, one for each port of the
//     model's vendor table (ethInfo, [app@249289]), and saves them with action
//     ui_port_set_speed and action_params the changed ports' numbers joined by
//     ",", in the table's order, waiting 20 s (sendConfig, [9946@5861]).
//
// Each page's save is its own write.

// ethernetSpeeds are the speed select's options (speedOptions,
// [9946@6700]).
var ethernetSpeeds = map[string]string{
	"auto": "0", "10_half": "1", "10_full": "2", "100_half": "3", "100_full": "4",
	"1000_full": "5", "2500_full": "6", "5000_full": "7", "10000_full": "8",
}

// ethernetPorts is the CR1000B's vendor table, in its order: each port's
// eth_port_speed number and the speeds its select offers: the base options
// with the extra ones the table lists for the port (every port drops both
// 10 Mbps options).
// The CR1000A's table isn't in the CR1000B's interface, so these names are
// the CR1000B's.
var ethernetPorts = []struct {
	attr, name, slot string
	speeds           []string
	field            func(*ethernetModel) *types.String
}{
	{"wan_port_speed", "WAN Port", "5", []string{"auto", "100_half", "100_full", "1000_full", "2500_full", "5000_full", "10000_full"},
		func(m *ethernetModel) *types.String { return &m.WANPortSpeed }},
	{"lan_10ge_port_speed", "LAN 10GE", "1", []string{"auto", "100_half", "100_full", "1000_full", "2500_full", "5000_full", "10000_full"},
		func(m *ethernetModel) *types.String { return &m.LAN10GEPortSpeed }},
	{"lan_port_1_speed", "LAN Port 1", "2", []string{"auto", "100_half", "100_full", "1000_full", "2500_full"},
		func(m *ethernetModel) *types.String { return &m.LANPort1Speed }},
	{"lan_port_2_speed", "LAN Port 2", "3", []string{"auto", "100_half", "100_full", "1000_full", "2500_full"},
		func(m *ethernetModel) *types.String { return &m.LANPort2Speed }},
}

type ethernetModel struct {
	ID               types.String `tfsdk:"id"`
	MTUMode          types.String `tfsdk:"mtu_mode"`
	MTU              types.Int64  `tfsdk:"mtu"`
	WANPortSpeed     types.String `tfsdk:"wan_port_speed"`
	LAN10GEPortSpeed types.String `tfsdk:"lan_10ge_port_speed"`
	LANPort1Speed    types.String `tfsdk:"lan_port_1_speed"`
	LANPort2Speed    types.String `tfsdk:"lan_port_2_speed"`
}

// NewEthernetResource returns `cr1000_ethernet`.
func NewEthernetResource() resource.Resource {
	attrs := map[string]schema.Attribute{"id": idAttribute()}
	for _, port := range ethernetPorts {
		attrs[port.attr] = storedString("The "+port.name+"'s speed and duplex (`eth_port_speed"+port.slot+"`): "+
			quoted(port.speeds)+". The page warns that a change disconnects the router for up to 30 seconds, and "+
			"that a speed the connected device doesn't support takes the port down.", stringvalidator.OneOf(port.speeds...))
	}
	connMTUAttributes(attrs, "eth")
	return &singleton[ethernetModel]{
		name:  "ethernet",
		what:  "the Ethernet settings",
		pages: []string{connPage, connPortPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's Ethernet LAN MTU, as Network Settings > Network Connections > Ethernet " +
				"Settings sets it, and its ports' speeds, as Network Settings > Port Configuration sets them. The ports " +
				"are the CR1000B's. The router has one: creating this resource adopts its settings, and destroying it " +
				"changes nothing.",
			Attributes: attrs,
		},
		read: func(p pages, prior *ethernetModel) (*ethernetModel, error) {
			m := &ethernetModel{ID: keepID(prior.ID)}
			var err error
			if m.MTUMode, m.MTU, err = connReadMTU(p, "eth"); err != nil {
				return nil, err
			}
			for _, port := range ethernetPorts {
				*port.field(m) = p.enumValue(connPortPage, "eth_port_speed"+port.slot, ethernetSpeeds)
			}
			return m, nil
		},
		validate: func(config *ethernetModel, diags *diag.Diagnostics) {
			connValidateMTU(config.MTUMode, config.MTU, diags)
		},
		modifyPlan: func(plan, state *ethernetModel) {
			if connLeft(plan.MTUMode, connStateString(state, func(m *ethernetModel) types.String { return m.MTUMode }), "manual") {
				plan.MTU = types.Int64Null()
			}
		},
		writes: func(p pages, plan, _, _ *ethernetModel) ([]client.Write, error) {
			var writes []client.Write
			c := newChanges(p)
			if err := connWriteMTU(c, p, "eth", plan.MTUMode, plan.MTU); err != nil {
				return nil, err
			}
			if !c.empty() {
				writes = append(writes, client.Write{Action: "ui_mtu_settings", Changes: c.list(), Wait: 3 * time.Second})
			}
			var changed []string
			for _, port := range ethernetPorts {
				key := "eth_port_speed" + port.slot
				before := len(c.out)
				c.enum(connPortPage, key, *port.field(plan), ethernetSpeeds)
				if len(c.out) > before {
					changed = append(changed, port.slot)
				}
			}
			if len(changed) > 0 {
				writes = append(writes, client.Write{
					Action: "ui_port_set_speed", Params: strings.Join(changed, ","), Changes: c.list(), Wait: 20 * time.Second,
				})
			}
			return writes, nil
		},
	}
}
