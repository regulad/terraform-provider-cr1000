// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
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

// Port Forwarding (Security & Firewall > Port Forwarding, chunk 156) lists
// cgi_firewall_port_forward.js's ROD portforwardings.portforwardings, each
// {id, enable, name, privateIP, port_rule_id, schedule_rule_id, forward_port,
// snat_enable, snat_id}, with the port rules (portrules) and schedule rules
// (schedulerules) they refer to (firewall spec 2.5). Its TR-069
// (readonly_portforwardings), UPnP (upnpportforwardings) and reserved-port
// (reservePort) rows are status, not settings, and stay out of this resource.
//
// Its Apply sends one db.cgi request, {"type":"edit","to":"forwardrule",
// "body":[...]}, with no wait: its creates, then its updates, then its
// deletes (saveButton, 156@37857). A create carries the typed ports, from
// which the router makes the rule an unnamed port rule of its own; an update
// carries the rule's id and that port rule's id with the ports rebuilt; a
// delete is {id, port_rule_id}. Unchanged rules aren't sent.
//
// Where this resource differs from the page:
//   - A rule on a named service (port_rule_id naming a service, which the page
//     can only enable, disable or delete) is created with port_rule_id and no
//     ports, and updated without ports, as the IPv6 Pinholes page sends a
//     named application (4215@38339). The page would rebuild such a rule's
//     ports from the service's destination ports, which risks rewriting the
//     service.
//   - An update sends the planned protocol on every item; the page sends TCP
//     ("1") after its protocol select changes, as its type then isn't an array.
//   - A rule moving between a service and typed ports, or between protocols
//     and ports that don't overlap, is deleted and created rather than
//     updated, so that no update points a service's id at typed ports.
//
// The router's rules have no key: names repeat and may be empty. A planned
// rule updates a router rule in place, keeping its ids, when they forward
// the same thing, or their ports would collide, or they share a name;
// otherwise the router's rule is deleted and the planned one created.

// forwardRow is a forward rule as the router stores it.
type forwardRow struct {
	ID             rulesScalar `json:"id"`
	Enable         rulesScalar `json:"enable"`
	Name           string      `json:"name"`
	PrivateIP      string      `json:"privateIP"`
	PortRuleID     rulesScalar `json:"port_rule_id"`
	ScheduleRuleID rulesScalar `json:"schedule_rule_id"`
	ForwardPort    rulesScalar `json:"forward_port"`
}

// forwardProtocols are the page's protocol select (156@4097).
var forwardProtocols = []string{"tcp", "udp", "both", "gre", "esp", "ah"}

var forwardType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"name":             types.StringType,
	"enabled":          types.BoolType,
	"protocol":         types.StringType,
	"ports":            types.SetType{ElemType: types.StringType},
	"service":          types.StringType,
	"internal_address": types.StringType,
	"forward_port":     types.Int64Type,
	"schedule":         types.StringType,
}}

type forwardsModel struct {
	ID    types.String `tfsdk:"id"`
	Rules types.Set    `tfsdk:"rules"`
}

type forwardModel struct {
	Name            types.String `tfsdk:"name"`
	Enabled         types.Bool   `tfsdk:"enabled"`
	Protocol        types.String `tfsdk:"protocol"`
	Ports           types.Set    `tfsdk:"ports"`
	Service         types.String `tfsdk:"service"`
	InternalAddress types.String `tfsdk:"internal_address"`
	ForwardPort     types.Int64  `tfsdk:"forward_port"`
	Schedule        types.String `tfsdk:"schedule"`
}

// forwardView is a rule's meaning, from the router or the plan.
type forwardView struct {
	name     string
	enabled  bool
	spec     rulesSpec
	addr     string
	fwd      int64 // 0 for the original ports
	schedule string
}

func (v forwardView) same(o forwardView) bool {
	return v.name == o.name && v.enabled == o.enabled && v.spec.key() == o.spec.key() &&
		rulesSameAddr(v.addr, o.addr) && v.fwd == o.fwd && v.schedule == o.schedule
}

// forwardRows reads the forward rules.
func forwardRows(p pages) ([]forwardRow, error) {
	var table struct {
		Rules []forwardRow `json:"portforwardings"`
	}
	if err := p.rod(portForwardPage, "portforwardings", &table); err != nil {
		return nil, err
	}
	return table.Rules, nil
}

func forwardViewOf(r forwardRow, t *svcTable, s rulesSchedules) forwardView {
	v := forwardView{name: r.Name, enabled: r.Enable.on(), spec: t.spec(r.PortRuleID), addr: r.PrivateIP}
	if n, ok := r.ForwardPort.int(); ok {
		v.fwd = n
	}
	v.schedule = rulesScheduleText(s.name(r.ScheduleRuleID))
	return v
}

// NewPortForwardsResource returns `cr1000_port_forwards`.
func NewPortForwardsResource() resource.Resource {
	return &singleton[forwardsModel]{
		name:  "port_forwards",
		what:  "the port forwarding rules",
		pages: []string{portForwardPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's port forwarding rules, as Security & Firewall > Port Forwarding lists " +
				"them: every one, so that a rule the configuration doesn't hold is deleted, and `rules = []` keeps the " +
				"router without any. The page's TR-069, UPnP and reserved-port rows aren't settings and aren't here. " +
				"The router has one table: creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"rules": schema.SetNestedAttribute{
					MarkdownDescription: "The rules (`portforwardings`): at most 128, less the router's reserved ports, as the page allows.",
					Required:            true,
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							MarkdownDescription: "The rule's name, the page's Application (`name`); unset for none.",
							Optional:            true,
							Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether the rule is on (`enable`); `true` by default.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(true),
						},
						"protocol": schema.StringAttribute{
							MarkdownDescription: "The protocol: " + quoted(forwardProtocols) + " (the port items' `type`). " +
								"Set this and `ports`, or `service`.",
							Optional:   true,
							Validators: []validator.String{stringvalidator.OneOf(forwardProtocols...)},
						},
						"ports": schema.SetAttribute{
							MarkdownDescription: "For `tcp`, `udp` and `both`: the original ports, each `\"p\"` or a range " +
								"`\"a-b\"` (the items' `dest_port`). None for `gre`, `esp` and `ah`.",
							ElementType: types.StringType,
							Optional:    true,
							Validators: []validator.Set{
								setvalidator.SizeAtLeast(1),
								setvalidator.ValueStringsAre(rulesPortValidator{}),
							},
						},
						"service": schema.StringAttribute{
							MarkdownDescription: "A named service (`port_rule_id`), in place of `protocol` and `ports`: a key " +
								"of `services` or `factory_services` in `cr1000_services`.",
							Optional:   true,
							Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"internal_address": schema.StringAttribute{
							MarkdownDescription: "The IPv4 address forwarded to, the page's `Fwd to Addr` (`privateIP`).",
							Required:            true,
							Validators:          []validator.String{rulesAddrValidator{refuse: []string{"0.0.0.0", "127.0.0.1", "255.255.255.255"}}},
						},
						"forward_port": schema.Int64Attribute{
							MarkdownDescription: "The port forwarded to, the page's Fwd to Port (`forward_port`), 1 to 65535; " +
								"unset to keep the original ports.",
							Optional: true,
							Validators: []validator.Int64{
								int64validator.Between(1, 65535),
							},
						},
						"schedule": schema.StringAttribute{
							MarkdownDescription: "The schedule rule the rule follows, by name (`schedule_rule_id`): a key of " +
								"`cr1000_schedules`' `rules`; unset for Always.",
							Optional: true,
						},
					}},
				},
			},
		},
		validate: func(config *forwardsModel, diags *diag.Diagnostics) {
			rules, ok := forwardConfigRules(config.Rules)
			if !ok {
				return
			}
			at := path.Root("rules")
			var custom []forwardModel
			for _, r := range rules {
				if msg := forwardCheck(r); msg != "" {
					diags.AddAttributeError(at, "Invalid port forwarding rule", msg)
					continue
				}
				if !r.Protocol.IsNull() && !r.Protocol.IsUnknown() && !r.Ports.IsUnknown() {
					custom = append(custom, r)
				}
			}
			for i := range custom {
				for j := i + 1; j < len(custom); j++ {
					a, b := custom[i], custom[j]
					if rulesProtocolsMeet(a.Protocol.ValueString(), b.Protocol.ValueString()) &&
						rulesOverlap(rulesSetStrings(a.Ports), rulesSetStrings(b.Ports)) {
						diags.AddAttributeError(at, "Colliding port forwarding rules", fmt.Sprintf(
							"Two rules forward the same %s port (%s and %s), which the page refuses.",
							a.Protocol.ValueString(), strings.Join(rulesSortPorts(rulesSetStrings(a.Ports)), ","),
							strings.Join(rulesSortPorts(rulesSetStrings(b.Ports)), ",")))
					}
				}
			}
		},
		read: func(p pages, prior *forwardsModel) (*forwardsModel, error) {
			rows, err := forwardRows(p)
			if err != nil {
				return nil, err
			}
			t, err := rulesReadPortRules(p, portForwardPage)
			if err != nil {
				return nil, err
			}
			s, err := rulesReadSchedules(p, portForwardPage)
			if err != nil {
				return nil, err
			}
			var priorAddrs []string
			if prev, ok := forwardConfigRules(prior.Rules); ok {
				for _, r := range prev {
					priorAddrs = append(priorAddrs, r.InternalAddress.ValueString())
				}
			}
			elems := []attr.Value{}
			seen := map[string]bool{}
			for _, r := range rows {
				v := forwardViewOf(r, t, s)
				obj := types.ObjectValueMust(forwardType.AttrTypes, map[string]attr.Value{
					"name":             rulesNullable(v.name),
					"enabled":          types.BoolValue(v.enabled),
					"protocol":         rulesNullable(v.spec.Protocol),
					"ports":            rulesStringSet(v.spec.Ports),
					"service":          rulesNullable(v.spec.Service),
					"internal_address": types.StringValue(rulesKeepText(v.addr, priorAddrs)),
					"forward_port":     forwardPortValue(v.fwd),
					"schedule":         s.name(r.ScheduleRuleID),
				})
				if k := obj.String(); !seen[k] {
					seen[k] = true
					elems = append(elems, obj)
				}
			}
			return &forwardsModel{ID: keepID(prior.ID), Rules: types.SetValueMust(forwardType, elems)}, nil
		},
		writes: func(p pages, plan, _, _ *forwardsModel) ([]client.Write, error) {
			rows, err := forwardRows(p)
			if err != nil {
				return nil, err
			}
			t, err := rulesReadPortRules(p, portForwardPage)
			if err != nil {
				return nil, err
			}
			s, err := rulesReadSchedules(p, portForwardPage)
			if err != nil {
				return nil, err
			}
			var reserved []int
			_ = p.rod(portForwardPage, "reservePort", &reserved)
			planned, err := forwardPlanned(plan.Rules)
			if err != nil {
				return nil, err
			}
			if n := len(planned) + len(reserved); n > 128 {
				return nil, fmt.Errorf("the plan has %d rules, and with the router's %d reserved ports that is over "+
					"the 128 the page allows", len(planned), len(reserved))
			}
			for _, v := range planned {
				if v.spec.Protocol == "tcp" || v.spec.Protocol == "both" {
					for _, rp := range reserved {
						if rulesOverlap(v.spec.Ports, []string{strconv.Itoa(rp)}) {
							return nil, fmt.Errorf("a rule forwards TCP port %d, which the router keeps for itself", rp)
						}
					}
				}
			}
			have := make([]forwardView, len(rows))
			for j, r := range rows {
				have[j] = forwardViewOf(r, t, s)
			}
			pairs, creates, deletes := rulesPair(len(planned), len(rows),
				func(i, j int) bool { return planned[i].same(have[j]) },
				func(i, j int) bool { return planned[i].spec.key() == have[j].spec.key() },
				func(i, j int) bool {
					a, b := planned[i].spec, have[j].spec
					return a.Service == "" && b.Service == "" && rulesProtocolsMeet(a.Protocol, b.Protocol) && rulesOverlap(a.Ports, b.Ports)
				},
				func(i, j int) bool {
					return planned[i].name != "" && planned[i].name == have[j].name &&
						(planned[i].spec.Service == "") == (have[j].spec.Service == "")
				},
			)
			var body []map[string]any
			for _, i := range creates {
				e, err := forwardElement("create", planned[i], t, s)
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
				e, err := forwardElement("update", v, t, s)
				if err != nil {
					return nil, err
				}
				e["id"] = row.ID.num()
				if v.spec.Service == "" {
					e["port_rule_id"] = row.PortRuleID.num()
				}
				body = append(body, e)
			}
			for _, j := range deletes {
				body = append(body, map[string]any{"id": rows[j].ID.num(), "port_rule_id": rows[j].PortRuleID.num(), "type": "delete"})
			}
			if len(body) == 0 {
				return nil, nil
			}
			return []client.Write{{DB: rulesEdit("forwardrule", body)}}, nil
		},
	}
}

// forwardElement is a create or update element of the batch, as saveButton
// builds them, without an update's ids.
func forwardElement(op string, v forwardView, t *svcTable, s rulesSchedules) (map[string]any, error) {
	sched, err := s.id(rulesNullable(v.schedule))
	if err != nil {
		return nil, err
	}
	e := map[string]any{
		"type": op, "enable": rulesFlag(v.enabled), "name": v.name, "privateIP": v.addr,
		// The page sends 0, a number, when Fwd to Port is the original
		// ports, else the typed port as a string; and the schedule's id
		// as a string, "0" for Always.
		"forward_port": any(0), "schedule_rule_id": sched,
	}
	if v.fwd != 0 {
		e["forward_port"] = strconv.FormatInt(v.fwd, 10)
	}
	if v.spec.Service != "" {
		id, err := t.serviceID(v.spec.Service)
		if err != nil {
			return nil, err
		}
		e["port_rule_id"] = id.num()
		return e, nil
	}
	e["ports"] = rulesCustomItems(v.spec.Protocol, v.spec.Ports)
	return e, nil
}

func forwardPortValue(n int64) types.Int64 {
	if n == 0 {
		return types.Int64Null()
	}
	return types.Int64Value(n)
}

// forwardConfigRules reads the configured or planned rules, unless unknown.
func forwardConfigRules(set types.Set) ([]forwardModel, bool) {
	if set.IsNull() || set.IsUnknown() {
		return nil, false
	}
	var rules []forwardModel
	if d := set.ElementsAs(context.Background(), &rules, false); d.HasError() {
		return nil, false
	}
	return rules, true
}

// forwardCheck returns why the page would refuse a rule, or "".
func forwardCheck(r forwardModel) string {
	if r.Protocol.IsUnknown() || r.Service.IsUnknown() || r.Ports.IsUnknown() || r.ForwardPort.IsUnknown() {
		return ""
	}
	ports := rulesSetStrings(r.Ports)
	switch {
	case r.Protocol.IsNull() == r.Service.IsNull():
		return "Each rule sets either protocol and ports, or service."
	case !r.Service.IsNull() && !r.Ports.IsNull():
		return fmt.Sprintf("The rule on service %q takes no ports: the service has them.", r.Service.ValueString())
	case !r.Protocol.IsNull():
		proto := r.Protocol.ValueString()
		portless := proto == "gre" || proto == "esp" || proto == "ah"
		if portless && (len(ports) > 0 || !r.ForwardPort.IsNull()) {
			return fmt.Sprintf("A %s rule has no ports and no forward_port.", proto)
		}
		if !portless && len(ports) == 0 {
			return fmt.Sprintf("A %s rule needs ports.", proto)
		}
	}
	for i := range ports {
		for j := i + 1; j < len(ports); j++ {
			if rulesOverlap(ports[i:i+1], ports[j:j+1]) {
				return fmt.Sprintf("A rule's ports %q and %q overlap, which the page refuses.", ports[i], ports[j])
			}
		}
	}
	if len(ports) == 1 && !r.ForwardPort.IsNull() && ports[0] == strconv.FormatInt(r.ForwardPort.ValueInt64(), 10) {
		return fmt.Sprintf("forward_port %s is the original port: leave it unset, as the router stores it.", ports[0])
	}
	return ""
}

// forwardPlanned reads the planned rules.
func forwardPlanned(set types.Set) ([]forwardView, error) {
	rules, ok := forwardConfigRules(set)
	if !ok {
		return nil, fmt.Errorf("the planned rules aren't known")
	}
	out := make([]forwardView, 0, len(rules))
	for _, r := range rules {
		out = append(out, forwardView{
			name:    r.Name.ValueString(),
			enabled: r.Enabled.ValueBool(),
			spec: rulesSpec{
				Service: r.Service.ValueString(), Protocol: r.Protocol.ValueString(),
				Ports: rulesSortPorts(rulesSetStrings(r.Ports)),
			},
			addr:     r.InternalAddress.ValueString(),
			fwd:      r.ForwardPort.ValueInt64(),
			schedule: rulesScheduleText(r.Schedule),
		})
	}
	// A stable order for the batch: by what is forwarded, then where.
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := out[i].spec.key(), out[j].spec.key(); a != b {
			return a < b
		}
		return out[i].addr < out[j].addr
	})
	return out, nil
}
