// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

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

// Port Triggering (Security & Firewall > Port Triggering, chunk 629) lists
// cgi_firewall_port_trigger.js's ROD porttriggers.porttriggers, each {id,
// enable, name, outgoing_ports: [item], incoming_ports: [item],
// schedule_rule_id}, of whose port lists the page uses only the first item
// (initialCgiValue, 629@29000), with the schedule rules (firewall spec 2.8).
// The incoming item's type is the rule's protocol.
//
// Its Apply sends one db.cgi request, {"type":"edit","to":"triggerrule",
// "body":[...]}, with no wait: creates, then updates, then deletes
// (saveButton, 629@35916). Each port list is one item {type, source_type 0,
// dest_type 2, dest_port "start:end"}, a single port as "p:p"; an update adds
// the rule's id and the two items' ids; a delete is {id}. schedule_rule_id is
// 0 for Always, else the rule's id.
//
// The page sends type 0 when it updates a rule whose loaded protocol isn't
// TCP, UDP or both; this resource sends the planned protocol, one of those.
// A planned rule updates a router rule in place, keeping its ids, when they
// share a name, or else their protocol and ports.

// triggerRow is a trigger rule as the router stores it.
type triggerRow struct {
	ID             rulesScalar `json:"id"`
	Enable         rulesScalar `json:"enable"`
	Name           string      `json:"name"`
	Outgoing       []svcItem   `json:"outgoing_ports"`
	Incoming       []svcItem   `json:"incoming_ports"`
	ScheduleRuleID rulesScalar `json:"schedule_rule_id"`
}

// triggerProtocols are the page's protocol select (629@12932).
var triggerProtocols = []string{"tcp", "udp", "both"}

var triggerType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"name":          types.StringType,
	"enabled":       types.BoolType,
	"protocol":      types.StringType,
	"trigger_ports": types.StringType,
	"forward_ports": types.StringType,
	"schedule":      types.StringType,
}}

type triggersModel struct {
	ID    types.String `tfsdk:"id"`
	Rules types.Set    `tfsdk:"rules"`
}

type triggerModel struct {
	Name         types.String `tfsdk:"name"`
	Enabled      types.Bool   `tfsdk:"enabled"`
	Protocol     types.String `tfsdk:"protocol"`
	TriggerPorts types.String `tfsdk:"trigger_ports"`
	ForwardPorts types.String `tfsdk:"forward_ports"`
	Schedule     types.String `tfsdk:"schedule"`
}

// triggerView is a trigger rule's meaning.
type triggerView struct {
	name, protocol, trigger, forward, schedule string
	enabled                                    bool
}

func triggerRows(p pages) ([]triggerRow, error) {
	var table struct {
		Rules []triggerRow `json:"porttriggers"`
	}
	if err := p.rod(portTriggerPage, "porttriggers", &table); err != nil {
		return nil, err
	}
	return table.Rules, nil
}

// triggerPortText reads a list's first item's ports: "p" for "p:p" or "p".
func triggerPortText(items []svcItem) string {
	if len(items) == 0 {
		return ""
	}
	text := rulesPortText(items[0].DestPort)
	if lo, hi, ok := rulesPortBounds(text); ok && lo == hi {
		return fmt.Sprint(lo)
	}
	return text
}

// triggerStoredPort is a port's text as the page sends it: "start:end".
func triggerStoredPort(text string) string {
	lo, hi, _ := rulesPortBounds(text)
	return fmt.Sprintf("%d:%d", lo, hi)
}

func triggerViewOf(r triggerRow, s rulesSchedules) triggerView {
	v := triggerView{name: r.Name, enabled: r.Enable.on(), trigger: triggerPortText(r.Outgoing), forward: triggerPortText(r.Incoming)}
	if len(r.Incoming) > 0 {
		v.protocol = rulesProtocolName(r.Incoming[0].Type)
	}
	v.schedule = rulesScheduleText(s.name(r.ScheduleRuleID))
	return v
}

// triggerReserved reports whether a port or range holds a port the router
// keeps for itself, which the page refuses (validRule, 629@31389).
func triggerReserved(text string) bool {
	lo, hi, ok := rulesPortBounds(text)
	if !ok {
		return false
	}
	for _, r := range rulesReservedPorts {
		if lo <= r && r <= hi {
			return true
		}
	}
	return false
}

// NewPortTriggersResource returns `cr1000_port_triggers`.
func NewPortTriggersResource() resource.Resource {
	portAttr := func(description string) schema.StringAttribute {
		return schema.StringAttribute{
			MarkdownDescription: description + " `\"p\"`, or a range `\"a-b\"`, from 1 to 65535, holding neither 4567 " +
				"nor 4577, which the router keeps for itself.",
			Required:   true,
			Validators: []validator.String{rulesPortValidator{}},
		}
	}
	return &singleton[triggersModel]{
		name:  "port_triggers",
		what:  "the port triggering rules",
		pages: []string{portTriggerPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's port triggering rules, as Security & Firewall > Port Triggering lists " +
				"them: every one, so that a rule the configuration doesn't hold is deleted, and `rules = []` keeps the " +
				"router without any. The router has one table: creating this resource adopts it, and destroying it " +
				"changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"rules": schema.SetNestedAttribute{
					MarkdownDescription: "The rules (`porttriggers`). No two may have the same protocol, ports, and schedule.",
					Required:            true,
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							MarkdownDescription: "The rule's name, the page's Application (`name`): letters, digits, `!`, `-` and `_`.",
							Required:            true,
							Validators: []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`(?i)^[0-9A-Z!\-_]+$`),
								"must hold only letters, digits, !, - and _")},
						},
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether the rule is on (`enable`); `true` by default.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(true),
						},
						"protocol": schema.StringAttribute{
							MarkdownDescription: "The protocol of both port ranges: " + quoted(triggerProtocols) + " (the items' `type`).",
							Required:            true,
							Validators:          []validator.String{stringvalidator.OneOf(triggerProtocols...)},
						},
						"trigger_ports": portAttr("The outgoing ports that trigger the rule, the page's Trig port range (`outgoing_ports`):"),
						"forward_ports": portAttr("The incoming ports then forwarded, the page's Fwd port range (`incoming_ports`):"),
						"schedule": schema.StringAttribute{
							MarkdownDescription: "The schedule rule the rule follows, by name (`schedule_rule_id`): a key of " +
								"`cr1000_schedules`' `rules`; unset for Always.",
							Optional: true,
						},
					}},
				},
			},
		},
		validate: func(config *triggersModel, diags *diag.Diagnostics) {
			rules, ok := triggerConfigRules(config.Rules)
			if !ok {
				return
			}
			seen := map[string]bool{}
			for _, r := range rules {
				for _, v := range []types.String{r.TriggerPorts, r.ForwardPorts} {
					if !v.IsNull() && !v.IsUnknown() && triggerReserved(v.ValueString()) {
						diags.AddAttributeError(path.Root("rules"), "Invalid port triggering rule", fmt.Sprintf(
							"Rule %q: ports %q hold 4567 or 4577, which the router keeps for itself.", r.Name.ValueString(), v.ValueString()))
					}
				}
				if r.Protocol.IsUnknown() || r.TriggerPorts.IsUnknown() || r.ForwardPorts.IsUnknown() || r.Schedule.IsUnknown() {
					continue
				}
				k := strings.Join([]string{r.Protocol.ValueString(), r.TriggerPorts.ValueString(), r.ForwardPorts.ValueString(), rulesScheduleText(r.Schedule)}, "|")
				if seen[k] {
					diags.AddAttributeError(path.Root("rules"), "Conflicting port triggering rules", fmt.Sprintf(
						"Two rules have the same protocol, ports, and schedule (rule %q), which the page refuses.", r.Name.ValueString()))
				}
				seen[k] = true
			}
		},
		read: func(p pages, prior *triggersModel) (*triggersModel, error) {
			rows, err := triggerRows(p)
			if err != nil {
				return nil, err
			}
			s, err := rulesReadSchedules(p, portTriggerPage)
			if err != nil {
				return nil, err
			}
			elems := []attr.Value{}
			seen := map[string]bool{}
			for _, r := range rows {
				v := triggerViewOf(r, s)
				obj := types.ObjectValueMust(triggerType.AttrTypes, map[string]attr.Value{
					"name":          types.StringValue(v.name),
					"enabled":       types.BoolValue(v.enabled),
					"protocol":      types.StringValue(v.protocol),
					"trigger_ports": types.StringValue(v.trigger),
					"forward_ports": types.StringValue(v.forward),
					"schedule":      s.name(r.ScheduleRuleID),
				})
				if k := obj.String(); !seen[k] {
					seen[k] = true
					elems = append(elems, obj)
				}
			}
			return &triggersModel{ID: keepID(prior.ID), Rules: types.SetValueMust(triggerType, elems)}, nil
		},
		writes: func(p pages, plan, _, _ *triggersModel) ([]client.Write, error) {
			rows, err := triggerRows(p)
			if err != nil {
				return nil, err
			}
			s, err := rulesReadSchedules(p, portTriggerPage)
			if err != nil {
				return nil, err
			}
			planned, err := triggerPlanned(plan.Rules)
			if err != nil {
				return nil, err
			}
			have := make([]triggerView, len(rows))
			for j, r := range rows {
				have[j] = triggerViewOf(r, s)
			}
			pairs, creates, deletes := rulesPair(len(planned), len(rows),
				func(i, j int) bool { return planned[i] == have[j] },
				func(i, j int) bool { return planned[i].name == have[j].name },
				func(i, j int) bool {
					a, b := planned[i], have[j]
					return a.protocol == b.protocol && a.trigger == b.trigger && a.forward == b.forward
				},
			)
			var body []map[string]any
			for _, i := range creates {
				e, err := triggerElement("create", planned[i], s, [2]any{})
				if err != nil {
					return nil, err
				}
				body = append(body, e)
			}
			sort.Slice(pairs, func(a, b int) bool { return pairs[a][1] < pairs[b][1] })
			for _, pr := range pairs {
				v, row := planned[pr[0]], rows[pr[1]]
				if v == have[pr[1]] {
					continue
				}
				var ids [2]any
				if len(row.Outgoing) > 0 {
					ids[0] = row.Outgoing[0].ID.num()
				}
				if len(row.Incoming) > 0 {
					ids[1] = row.Incoming[0].ID.num()
				}
				e, err := triggerElement("update", v, s, ids)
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
			return []client.Write{{DB: rulesEdit("triggerrule", body)}}, nil
		},
	}
}

// triggerElement is a create or update element, as saveButton builds them,
// without an update's rule id; itemIDs are the outgoing and incoming items'
// ids an update sends, nil for none.
func triggerElement(op string, v triggerView, s rulesSchedules, itemIDs [2]any) (map[string]any, error) {
	sched, err := s.id(rulesNullable(v.schedule))
	if err != nil {
		return nil, err
	}
	t := rulesProtocols[v.protocol]
	out := map[string]any{"source_type": 0, "dest_type": 2, "type": t, "dest_port": triggerStoredPort(v.trigger)}
	in := map[string]any{"type": t, "source_type": 0, "dest_type": 2, "dest_port": triggerStoredPort(v.forward)}
	if itemIDs[0] != nil {
		out["id"] = itemIDs[0]
	}
	if itemIDs[1] != nil {
		in["id"] = itemIDs[1]
	}
	return map[string]any{
		"type": op, "enable": rulesFlag(v.enabled), "name": v.name,
		"outgoing_ports": []map[string]any{out}, "incoming_ports": []map[string]any{in},
		"schedule_rule_id": rulesScalar(sched).num(),
	}, nil
}

func triggerConfigRules(set types.Set) ([]triggerModel, bool) {
	if set.IsNull() || set.IsUnknown() {
		return nil, false
	}
	var rules []triggerModel
	if d := set.ElementsAs(context.Background(), &rules, false); d.HasError() {
		return nil, false
	}
	return rules, true
}

func triggerPlanned(set types.Set) ([]triggerView, error) {
	rules, ok := triggerConfigRules(set)
	if !ok {
		return nil, fmt.Errorf("the planned rules aren't known")
	}
	out := make([]triggerView, 0, len(rules))
	for _, r := range rules {
		out = append(out, triggerView{
			name: r.Name.ValueString(), enabled: r.Enabled.ValueBool(), protocol: r.Protocol.ValueString(),
			trigger: r.TriggerPorts.ValueString(), forward: r.ForwardPorts.ValueString(), schedule: rulesScheduleText(r.Schedule),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].name != out[j].name {
			return out[i].name < out[j].name
		}
		return out[i].trigger < out[j].trigger
	})
	return out, nil
}
