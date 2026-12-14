// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Static NAT (Network Settings > Static NAT, chunks 4683 and 8267) lists
// cgi_firewall_static_nat.js's ROD staticnats, whose table key is staticNAT
// (getROD("staticnats")["staticNAT"]), each {id, enable, privateIP,
// publicIP, enable_portf, port_rule}, port_rule a comma-separated list of
// port rule ids or "" (firewall spec 2.9). The page also reads cfg wan_proto,
// wan_dhcp4_addr and uci_wan_dhcp4_addr, to refuse the WAN address as a
// rule's private address.
//
// Its Apply sends one db.cgi request, {"type":"edit","to":"staticnat",
// "body":[...]}, with no wait: creates, then updates, then deletes
// (saveButton, 8267@24778). A rule's selected services go in port_rule; each
// typed (Custom) port goes in ports as a whole port rule of its own, {id
// "new<n>", name "", description "", ports: [one item]}, from which,
// presumably, the router makes an unnamed port rule and lists it in
// port_rule. An update sends the ids the rule keeps in port_rule and only new
// typed ports in ports; a delete is {id}.
//
// This resource reads a listed unnamed port rule's items as typed ports,
// as the page shows them (selectPortRuleText). It sends a typed port's type
// as a number; the page sends the string "1" or "2" unless the port was
// added through "Add another entry". A planned rule updates a router rule in
// place, keeping its id, when they share the private address, or else the
// public one.

// staticNATRow is a static NAT rule as the router stores it.
type staticNATRow struct {
	ID          rulesScalar `json:"id"`
	Enable      rulesScalar `json:"enable"`
	PrivateIP   string      `json:"privateIP"`
	PublicIP    string      `json:"publicIP"`
	EnablePortf rulesScalar `json:"enable_portf"`
	PortRule    rulesScalar `json:"port_rule"`
}

// staticNATPortsAttribute is a protocol's typed ports, the page's Custom
// with that protocol picked (its Custom Protocol select, 8267@5820, offers
// TCP and UDP).
func staticNATPortsAttribute(protocol string) schema.SetAttribute {
	return schema.SetAttribute{
		MarkdownDescription: "Typed " + protocol + " ports mapped, the page's Custom: each a port `\"p\"` or a range `\"a-b\"`, " +
			"each kept as an unnamed port rule of its own (`ports`).",
		ElementType: types.StringType,
		Optional:    true,
		Validators: []validator.Set{
			setvalidator.SizeAtLeast(1),
			setvalidator.ValueStringsAre(rulesPortValidator{equalRange: true}),
		},
	}
}

var staticNATType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"enabled":          types.BoolType,
	"internal_address": types.StringType,
	"public_address":   types.StringType,
	"port_forwarding":  types.BoolType,
	"services":         types.SetType{ElemType: types.StringType},
	"tcp_ports":        types.SetType{ElemType: types.StringType},
	"udp_ports":        types.SetType{ElemType: types.StringType},
}}

type staticNATsModel struct {
	ID    types.String `tfsdk:"id"`
	Rules types.Set    `tfsdk:"rules"`
}

type staticNATModel struct {
	Enabled         types.Bool   `tfsdk:"enabled"`
	InternalAddress types.String `tfsdk:"internal_address"`
	PublicAddress   types.String `tfsdk:"public_address"`
	PortForwarding  types.Bool   `tfsdk:"port_forwarding"`
	Services        types.Set    `tfsdk:"services"`
	TCPPorts        types.Set    `tfsdk:"tcp_ports"`
	UDPPorts        types.Set    `tfsdk:"udp_ports"`
}

// staticNATPort is a typed port: "tcp/80".
type staticNATPort struct{ protocol, port string }

func (p staticNATPort) String() string { return p.protocol + "/" + p.port }

// staticNATView is a rule's meaning.
type staticNATView struct {
	enabled, portf  bool
	private, public string
	services        []string // sorted
	custom          []staticNATPort
}

func (v staticNATView) key() string {
	var custom []string
	for _, c := range v.custom {
		custom = append(custom, c.String())
	}
	sort.Strings(custom)
	return fmt.Sprintf("%t|%t|%s|%s", v.enabled, v.portf, strings.Join(v.services, ","), strings.Join(custom, ","))
}

func (v staticNATView) same(o staticNATView) bool {
	return v.key() == o.key() && rulesSameAddr(v.private, o.private) && rulesSameAddr(v.public, o.public)
}

func staticNATRows(p pages) ([]staticNATRow, error) {
	var table struct {
		Rules []staticNATRow `json:"staticNAT"`
	}
	if err := p.rod(staticNATPage, "staticnats", &table); err != nil {
		return nil, err
	}
	return table.Rules, nil
}

// staticNATIDs splits port_rule.
func staticNATIDs(r staticNATRow) []string {
	var ids []string
	for _, id := range strings.Split(string(r.PortRule), ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// staticNATPortOf is an unnamed port rule's item as a typed port.
func staticNATPortOf(it svcItem) staticNATPort {
	return staticNATPort{protocol: rulesProtocolName(it.Type), port: rulesPortText(it.DestPort)}
}

func staticNATViewOf(r staticNATRow, t *svcTable) staticNATView {
	v := staticNATView{enabled: r.Enable.on(), portf: r.EnablePortf.on(), private: r.PrivateIP, public: r.PublicIP}
	for _, id := range staticNATIDs(r) {
		row, ok := t.byID[id]
		switch {
		case !ok:
			v.services = append(v.services, "#"+id)
		case row.Name != "":
			v.services = append(v.services, row.Name)
		default:
			for _, it := range row.Ports {
				v.custom = append(v.custom, staticNATPortOf(it))
			}
		}
	}
	sort.Strings(v.services)
	return v
}

// NewStaticNATResource returns `cr1000_static_nat`.
func NewStaticNATResource() resource.Resource {
	return &singleton[staticNATsModel]{
		name:  "static_nat",
		what:  "the static NAT rules",
		pages: []string{staticNATPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's static NAT rules, as Network Settings > Static NAT lists them: every one, " +
				"so that a rule the configuration doesn't hold is deleted, and `rules = []` keeps the router without " +
				"any. The router has one table: creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"rules": schema.SetNestedAttribute{
					MarkdownDescription: "The rules (`staticNAT` in `staticnats`): at most 128, no two with the same " +
						"internal or public address.",
					Required: true,
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether the rule is on (`enable`); `true` by default.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(true),
						},
						"internal_address": schema.StringAttribute{
							MarkdownDescription: "The LAN device's IPv4 address (`privateIP`); not the router's WAN address.",
							Required:            true,
							Validators:          []validator.String{rulesAddrValidator{refuse: []string{"0.0.0.0"}}},
						},
						"public_address": schema.StringAttribute{
							MarkdownDescription: "The public IPv4 address it is mapped to (`publicIP`): first octet below 240, not `0.0.0.0`.",
							Required:            true,
							Validators:          []validator.String{rulesAddrValidator{refuse: []string{"0.0.0.0"}}},
						},
						// Required, with no default: a second attribute with a
						// default in a set's element gets its default over its
						// configured value whenever another such attribute is
						// unset (terraform-plugin-framework v1.19 looks the
						// configured value up by the planned element).
						"port_forwarding": schema.BoolAttribute{
							MarkdownDescription: "The page's Enabled Port forward (`enable_portf`): whether only `services` " +
								"and the typed ports are mapped.",
							Required: true,
						},
						"services": schema.SetAttribute{
							MarkdownDescription: "Named services mapped (`port_rule`), by name: keys of `services` or " +
								"`factory_services` in `cr1000_services`.",
							ElementType: types.StringType,
							Optional:    true,
							Validators: []validator.Set{
								setvalidator.SizeAtLeast(1),
								setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
							},
						},
						"tcp_ports": staticNATPortsAttribute("TCP"),
						"udp_ports": staticNATPortsAttribute("UDP"),
					}},
				},
			},
		},
		validate: func(config *staticNATsModel, diags *diag.Diagnostics) {
			rules, ok := staticNATConfigRules(config.Rules)
			if !ok {
				return
			}
			var privates, publics []string
			for _, r := range rules {
				if !r.PublicAddress.IsNull() && !r.PublicAddress.IsUnknown() {
					if a, ok := rulesIPv4(r.PublicAddress.ValueString()); ok && a.As4()[0] >= 240 {
						diags.AddAttributeError(path.Root("rules"), "Invalid static NAT rule", fmt.Sprintf(
							"public_address %s: its first octet must be below 240.", a))
					}
				}
				for _, pair := range []struct {
					v    types.String
					seen *[]string
					what string
				}{{r.InternalAddress, &privates, "internal_address"}, {r.PublicAddress, &publics, "public_address"}} {
					if pair.v.IsNull() || pair.v.IsUnknown() {
						continue
					}
					for _, s := range *pair.seen {
						if rulesSameAddr(s, pair.v.ValueString()) {
							diags.AddAttributeError(path.Root("rules"), "Duplicate static NAT rules", fmt.Sprintf(
								"Two rules have the %s %s, which the page refuses.", pair.what, s))
						}
					}
					*pair.seen = append(*pair.seen, pair.v.ValueString())
				}
			}
		},
		read: func(p pages, prior *staticNATsModel) (*staticNATsModel, error) {
			rows, err := staticNATRows(p)
			if err != nil {
				return nil, err
			}
			t, err := rulesReadPortRules(p, staticNATPage)
			if err != nil {
				return nil, err
			}
			var priorAddrs []string
			if prev, ok := staticNATConfigRules(prior.Rules); ok {
				for _, r := range prev {
					priorAddrs = append(priorAddrs, r.InternalAddress.ValueString(), r.PublicAddress.ValueString())
				}
			}
			elems := []attr.Value{}
			seen := map[string]bool{}
			for _, r := range rows {
				v := staticNATViewOf(r, t)
				byProto := map[string][]string{}
				dup := map[staticNATPort]bool{}
				for _, c := range v.custom {
					if !dup[c] {
						dup[c] = true
						byProto[c.protocol] = append(byProto[c.protocol], c.port)
					}
				}
				obj := types.ObjectValueMust(staticNATType.AttrTypes, map[string]attr.Value{
					"enabled":          types.BoolValue(v.enabled),
					"internal_address": types.StringValue(rulesKeepText(v.private, priorAddrs)),
					"public_address":   types.StringValue(rulesKeepText(v.public, priorAddrs)),
					"port_forwarding":  types.BoolValue(v.portf),
					"services":         rulesStringSet(v.services),
					"tcp_ports":        rulesStringSet(byProto["tcp"]),
					"udp_ports":        rulesStringSet(byProto["udp"]),
				})
				if k := obj.String(); !seen[k] {
					seen[k] = true
					elems = append(elems, obj)
				}
			}
			return &staticNATsModel{ID: keepID(prior.ID), Rules: types.SetValueMust(staticNATType, elems)}, nil
		},
		writes: func(p pages, plan, _, _ *staticNATsModel) ([]client.Write, error) {
			rows, err := staticNATRows(p)
			if err != nil {
				return nil, err
			}
			t, err := rulesReadPortRules(p, staticNATPage)
			if err != nil {
				return nil, err
			}
			planned, err := staticNATPlanned(plan.Rules)
			if err != nil {
				return nil, err
			}
			if len(planned) > 128 {
				return nil, fmt.Errorf("the plan has %d rules, over the 128 the page allows", len(planned))
			}
			// The page refuses the WAN address as a private address: the
			// DHCP one, or the static one when wan_proto is static.
			wan := p.value(staticNATPage, "wan_dhcp4_addr")
			if p.value(staticNATPage, "wan_proto") == "static" {
				wan = p.value(staticNATPage, "uci_wan_dhcp4_addr")
			}
			for _, v := range planned {
				if wan != "" && rulesSameAddr(v.private, wan) {
					return nil, fmt.Errorf("internal_address %s is the router's WAN address, which the page refuses", v.private)
				}
			}
			have := make([]staticNATView, len(rows))
			for j, r := range rows {
				have[j] = staticNATViewOf(r, t)
			}
			pairs, creates, deletes := rulesPair(len(planned), len(rows),
				func(i, j int) bool { return planned[i].same(have[j]) },
				func(i, j int) bool { return rulesSameAddr(planned[i].private, have[j].private) },
				func(i, j int) bool { return rulesSameAddr(planned[i].public, have[j].public) },
			)
			var body []map[string]any
			for _, i := range creates {
				e, err := staticNATElement("create", planned[i], nil, t)
				if err != nil {
					return nil, err
				}
				body = append(body, e)
			}
			sort.Slice(pairs, func(a, b int) bool { return pairs[a][1] < pairs[b][1] })
			for _, pr := range pairs {
				v, row := planned[pr[0]], rows[pr[1]]
				if v.same(have[pr[1]]) {
					continue
				}
				e, err := staticNATElement("update", v, &row, t)
				if err != nil {
					return nil, err
				}
				e["id"] = row.ID.num()
				body = append(body, e)
			}
			for _, j := range deletes {
				body = append(body, map[string]any{"id": rows[j].ID.num(), "type": "delete"})
			}
			if len(body) == 0 {
				return nil, nil
			}
			return []client.Write{{DB: rulesEdit("staticnat", body)}}, nil
		},
	}
}

// staticNATElement is a create or update element, as saveButton builds
// them, without an update's id: port_rule lists the ids the router's rule
// (row, nil for a create) keeps, then the newly selected services'; ports
// holds a port rule for each new typed port.
func staticNATElement(op string, v staticNATView, row *staticNATRow, t *svcTable) (map[string]any, error) {
	wantSvc := map[string]bool{}
	for _, name := range v.services {
		wantSvc[name] = true
	}
	wantPort := map[staticNATPort]bool{}
	for _, c := range v.custom {
		wantPort[c] = true
	}
	var ids []string
	if row != nil {
		for _, id := range staticNATIDs(*row) {
			r, ok := t.byID[id]
			if !ok {
				continue
			}
			if r.Name != "" {
				if wantSvc[r.Name] {
					ids = append(ids, id)
					delete(wantSvc, r.Name)
				}
				continue
			}
			keep := len(r.Ports) > 0
			for _, it := range r.Ports {
				keep = keep && wantPort[staticNATPortOf(it)]
			}
			if keep {
				ids = append(ids, id)
				for _, it := range r.Ports {
					delete(wantPort, staticNATPortOf(it))
				}
			}
		}
	}
	for _, name := range v.services {
		if !wantSvc[name] {
			continue
		}
		id, err := t.serviceID(name)
		if err != nil {
			return nil, err
		}
		ids = append(ids, string(id))
	}
	ports := []map[string]any{}
	for _, c := range v.custom {
		if !wantPort[c] {
			continue
		}
		delete(wantPort, c)
		stored, dt := rulesStoredPort(c.port)
		ports = append(ports, map[string]any{
			"id": fmt.Sprintf("new%d", len(ports)), "name": "", "description": "",
			"ports": []map[string]any{{"type": rulesProtocols[c.protocol], "source_type": 0, "source_port": "", "dest_type": dt, "dest_port": stored}},
		})
	}
	return map[string]any{
		"type": op, "enable": rulesFlag(v.enabled), "privateIP": v.private, "publicIP": v.public,
		"enable_portf": rulesFlag(v.portf), "port_rule": strings.Join(ids, ","), "ports": ports,
	}, nil
}

func staticNATConfigRules(set types.Set) ([]staticNATModel, bool) {
	if set.IsNull() || set.IsUnknown() {
		return nil, false
	}
	var rules []staticNATModel
	if d := set.ElementsAs(context.Background(), &rules, false); d.HasError() {
		return nil, false
	}
	return rules, true
}

func staticNATPlanned(set types.Set) ([]staticNATView, error) {
	rules, ok := staticNATConfigRules(set)
	if !ok {
		return nil, fmt.Errorf("the planned rules aren't known")
	}
	out := make([]staticNATView, 0, len(rules))
	for _, r := range rules {
		v := staticNATView{
			enabled: r.Enabled.ValueBool(), portf: r.PortForwarding.ValueBool(),
			private: r.InternalAddress.ValueString(), public: r.PublicAddress.ValueString(),
			services: rulesSetStrings(r.Services),
		}
		sort.Strings(v.services)
		for proto, ports := range map[string]types.Set{"tcp": r.TCPPorts, "udp": r.UDPPorts} {
			for _, p := range rulesSortPorts(rulesSetStrings(ports)) {
				v.custom = append(v.custom, staticNATPort{protocol: proto, port: p})
			}
		}
		sort.SliceStable(v.custom, func(i, j int) bool { return v.custom[i].protocol < v.custom[j].protocol })
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].private < out[j].private })
	return out, nil
}
