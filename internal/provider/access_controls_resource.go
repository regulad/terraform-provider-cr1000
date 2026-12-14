// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Access Control (Security & Firewall > Access Control, chunks 4683 and
// 2494) lists cgi_firewall_access_control.js's ROD
// accesscontrols.accesscontrols, each {id, netobj_id, port_rule_id,
// schedule_rule_id, ...}, rules that block LAN devices from internet
// services. It reads the same page's ROD netobjs, portrules and
// schedulerules to name them. It writes db.cgi's table accesscontrol one
// rule per request (addButton, 2494@14130): create {enable: 1, netobj_id,
// port_rule_id, schedule_rule_id, new_devices}, update the same with id,
// and delete as an edit batch of one, [{id, type: "delete"}] (2494@16898).
// Waits are none: the page reloads when db.cgi answers.
//
//   - netobj_id is "0" for any device, or a network object's id as a string.
//     A device picked from the page's device list is sent as its IPv4
//     address in new_devices, with netobj_id "", and the router makes an
//     unnamed network object for it, which the page shows by its
//     items[0].field1 (initialCgiValue, 2494@9185; inferred, as the spec
//     says).
//   - port_rule_id is "0" for any service, or named port rules' ids as
//     strings, sorted as strings and joined with commas (app.js@172881).
//   - schedule_rule_id is the number 0 for always, or a schedule rule's id as
//     a string.
//
// The page has no switch for a rule, and always sends enable 1; nor does it
// name rules, so this resource keeps them as a set, and matches the router's
// rules to the plan's by what they hold, keeping the ids of those that stay.
const aclPage = "firewall_access_control"

var aclRuleType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"network_object": types.StringType,
	"device_ip":      types.StringType,
	"services":       types.SetType{ElemType: types.StringType},
	"schedule":       types.StringType,
}}

type accessControlsModel struct {
	ID    types.String `tfsdk:"id"`
	Rules types.Set    `tfsdk:"rules"`
}

// aclRow is an access control rule as the router lists it.
type aclRow struct {
	ID             fwText `json:"id"`
	Enable         fwText `json:"enable"`
	NetobjID       fwText `json:"netobj_id"`
	PortRuleID     fwText `json:"port_rule_id"`
	ScheduleRuleID fwText `json:"schedule_rule_id"`
	NewDevices     fwText `json:"new_devices"`
}

// aclRows reads a page's access control rules.
func aclRows(p pages, page string) ([]aclRow, error) {
	var table struct {
		Rules []aclRow `json:"accesscontrols"`
	}
	if err := p.rod(page, "accesscontrols", &table); err != nil {
		return nil, err
	}
	return table.Rules, nil
}

// aclPortRule is a port rule as the page lists it, for its name.
type aclPortRule struct {
	ID   fwText `json:"id"`
	Name string `json:"name"`
}

// aclRule is a rule as this resource compares it: what it blocks, by name.
type aclRule struct {
	NetworkObject string   // a named network object, or ""
	DeviceIP      string   // a device's IPv4 address, or ""; both "" is any
	Services      []string // port rule names, sorted; none is any
	Schedule      string   // a schedule rule's name; "" is always
	disabled      bool     // the router's enable is 0, which no plan has
}

func (r aclRule) key() string {
	return fmt.Sprintf("%q|%q|%q|%q|%t", r.NetworkObject, r.DeviceIP, strings.Join(r.Services, "\x00"), r.Schedule, r.disabled)
}

func (r aclRule) device() string { return r.NetworkObject + "|" + r.DeviceIP }

func (r aclRule) value() attr.Value {
	str := func(s string) types.String {
		if s == "" {
			return types.StringNull()
		}
		return types.StringValue(s)
	}
	services := types.SetNull(types.StringType)
	if len(r.Services) > 0 {
		services = fwStringSet(r.Services)
	}
	return types.ObjectValueMust(aclRuleType.AttrTypes, map[string]attr.Value{
		"network_object": str(r.NetworkObject),
		"device_ip":      str(r.DeviceIP),
		"services":       services,
		"schedule":       str(r.Schedule),
	})
}

// aclTables are the tables the page names a rule's parts from.
type aclTables struct {
	netobjs   map[string]netobjRow // by id
	portRules []aclPortRule
	schedules map[string]scheduleRow // by name
}

func aclReadTables(p pages) (*aclTables, error) {
	t := &aclTables{netobjs: map[string]netobjRow{}}
	rows, err := netobjRows(p, aclPage)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		t.netobjs[string(r.ID)] = r
	}
	var ports struct {
		Rules []aclPortRule `json:"portrules"`
	}
	if err := p.rod(aclPage, "portrules", &ports); err != nil {
		return nil, err
	}
	t.portRules = ports.Rules
	if t.schedules, err = readScheduleRows(p, aclPage); err != nil {
		return nil, err
	}
	return t, nil
}

// rule names a router rule's parts.
func (t *aclTables) rule(r aclRow) (aclRule, error) {
	out := aclRule{disabled: string(r.Enable) == "0"}
	switch id := string(r.NetobjID); {
	case id == "" && r.NewDevices != "" && !strings.Contains(string(r.NewDevices), ","):
		out.DeviceIP = string(r.NewDevices)
	case strings.Contains(id, ",") || (id == "" && r.NewDevices != ""):
		return out, fmt.Errorf("access control rule %s blocks several devices (%q), which neither the interface "+
			"nor this resource writes: edit it on the router's Access Control page", r.ID, id+string(r.NewDevices))
	case id == "0" || id == "":
	default:
		obj, ok := t.netobjs[id]
		switch {
		case !ok:
			return out, fmt.Errorf("access control rule %s blocks network object %s, which the router doesn't list", r.ID, id)
		case obj.Name != "":
			out.NetworkObject = obj.Name
		case len(obj.Items) == 0:
			return out, fmt.Errorf("access control rule %s blocks network object %s, which is unnamed and empty", r.ID, id)
		default:
			out.DeviceIP = string(obj.Items[0].Field1)
		}
	}
	if ids := string(r.PortRuleID); ids != "0" && ids != "" {
		for _, id := range strings.Split(ids, ",") {
			name := ""
			for _, pr := range t.portRules {
				if string(pr.ID) == strings.TrimSpace(id) {
					name = pr.Name
				}
			}
			if name == "" {
				return out, fmt.Errorf("access control rule %s blocks port rule %s, which isn't a named port rule "+
					"the router lists", r.ID, id)
			}
			out.Services = append(out.Services, name)
		}
		sort.Strings(out.Services)
	}
	if id := string(r.ScheduleRuleID); id != "0" && id != "" {
		for name, s := range t.schedules {
			if s.ID.String() == id {
				out.Schedule = name
			}
		}
		if out.Schedule == "" {
			return out, fmt.Errorf("access control rule %s follows schedule rule %s, which the router doesn't list", r.ID, id)
		}
	}
	return out, nil
}

// body is the create or update request's body for rule, replacing row when
// not nil, as addButton builds it.
func (t *aclTables) body(rule aclRule, row *aclRow, rowRule *aclRule) (map[string]any, error) {
	b := map[string]any{"enable": 1, "netobj_id": "0", "port_rule_id": "0", "schedule_rule_id": 0, "new_devices": ""}
	switch {
	case rule.NetworkObject != "":
		id := ""
		for _, obj := range t.netobjs {
			if obj.Name == rule.NetworkObject {
				id = string(obj.ID)
			}
		}
		if id == "" {
			return nil, fmt.Errorf("the router has no network object named %q: declare it in `cr1000_network_objects`, "+
				"which this resource should depend on", rule.NetworkObject)
		}
		b["netobj_id"] = id
	case rule.DeviceIP != "":
		if rowRule != nil && rowRule.DeviceIP == rule.DeviceIP && row.NetobjID != "" {
			// The rule already blocks the device through its unnamed object:
			// keep it, as the page keeps a rule's objects by id when their
			// list is unchanged, rather than having the router make another.
			b["netobj_id"] = string(row.NetobjID)
		} else {
			b["netobj_id"] = ""
			b["new_devices"] = rule.DeviceIP
		}
	}
	if len(rule.Services) > 0 {
		var ids []string
		for _, name := range rule.Services {
			var found []string
			for _, pr := range t.portRules {
				if pr.Name == name {
					found = append(found, string(pr.ID))
				}
			}
			switch len(found) {
			case 0:
				return nil, fmt.Errorf("the router has no named port rule %q: declare it on Security & Firewall > "+
					"Port Forwarding Rules, or with the resource that manages them, which this resource should depend on", name)
			case 1:
				ids = append(ids, found[0])
			default:
				return nil, fmt.Errorf("the router has %d port rules named %q", len(found), name)
			}
		}
		sort.Strings(ids) // As strings, as the page sorts them.
		b["port_rule_id"] = strings.Join(ids, ",")
	}
	if rule.Schedule != "" {
		s, ok := t.schedules[rule.Schedule]
		if !ok {
			return nil, fmt.Errorf("the router has no schedule rule named %q: declare it in `cr1000_schedules`, which "+
				"this resource should depend on", rule.Schedule)
		}
		b["schedule_rule_id"] = s.ID.String()
	}
	if row != nil {
		b["id"] = fwID(row.ID)
	}
	return b, nil
}

// aclPlanned reads the planned rules.
func aclPlanned(rules types.Set) ([]aclRule, error) {
	var out []aclRule
	for _, v := range rules.Elements() {
		obj, ok := v.(types.Object)
		if !ok || !fullyKnown(obj) {
			return nil, fmt.Errorf("a rule isn't known")
		}
		a := obj.Attributes()
		str := func(name string) string {
			s, _ := a[name].(types.String)
			return s.ValueString()
		}
		services, _ := fwStrings(a["services"])
		out = append(out, aclRule{
			NetworkObject: str("network_object"),
			DeviceIP:      str("device_ip"),
			Services:      services,
			Schedule:      str("schedule"),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key() < out[j].key() })
	return out, nil
}

// NewAccessControlsResource returns `cr1000_access_controls`.
func NewAccessControlsResource() resource.Resource {
	return &singleton[accessControlsModel]{
		name:  "access_controls",
		what:  "the access control rules",
		pages: []string{aclPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's access control rules, as Security & Firewall > Access Control lists " +
				"them: each blocks LAN devices from internet services. Every rule is this resource's, so that a rule " +
				"the configuration doesn't hold is deleted, and `rules = []` keeps the router without any, which is " +
				"how access control is off. Rules name a network object (`cr1000_network_objects`), port rules and a " +
				"schedule rule (`cr1000_schedules`), which must exist before the rule: make this resource depend on " +
				"those that declare them. The router has one table: creating this resource adopts it, and destroying " +
				"it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"rules": schema.SetNestedAttribute{
					MarkdownDescription: "The rules. Rules have no names: a changed rule is updated in place where " +
						"the router has one to spare, keeping its ID.",
					Required: true,
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"network_object": schema.StringAttribute{
							MarkdownDescription: "The devices blocked: a named network object, by name (`netobj_id`). " +
								"Leave this and `device_ip` unset to block every device.",
							Optional: true,
							Validators: []validator.String{
								stringvalidator.LengthAtLeast(1),
								stringvalidator.ConflictsWith(path.MatchRelative().AtParent().AtName("device_ip")),
							},
						},
						"device_ip": schema.StringAttribute{
							MarkdownDescription: "The device blocked, by its IPv4 address, as the page's device list " +
								"picks one (`new_devices`). The router keeps it as an unnamed network object, which " +
								"cr1000_network_objects never touches; this resource reads the rule back by that " +
								"object's address.",
							Optional:   true,
							Validators: []validator.String{fwIPv4Validator()},
						},
						"services": schema.SetAttribute{
							MarkdownDescription: "The services blocked: named port rules, by name (`port_rule_id`), as " +
								"Security & Firewall > Port Forwarding Rules lists them. Unset blocks every service.",
							ElementType: types.StringType,
							Optional:    true,
							Validators: []validator.Set{
								setvalidator.SizeAtLeast(1),
								setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1)),
							},
						},
						"schedule": schema.StringAttribute{
							MarkdownDescription: "The schedule rule the rule follows, by name (`schedule_rule_id`). " +
								"Unset is always.",
							Optional:   true,
							Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
						},
					}},
				},
			},
		},
		read: func(p pages, prior *accessControlsModel) (*accessControlsModel, error) {
			rows, err := aclRows(p, aclPage)
			if err != nil {
				return nil, err
			}
			t, err := aclReadTables(p)
			if err != nil {
				return nil, err
			}
			var rules []attr.Value
			for _, row := range rows {
				r, err := t.rule(row)
				if err != nil {
					return nil, err
				}
				rules = append(rules, r.value())
			}
			return &accessControlsModel{ID: keepID(prior.ID), Rules: types.SetValueMust(aclRuleType, rules)}, nil
		},
		writes: func(p pages, plan, _, _ *accessControlsModel) ([]client.Write, error) {
			rows, err := aclRows(p, aclPage)
			if err != nil {
				return nil, err
			}
			sort.Slice(rows, func(i, j int) bool { return fwIDLess(rows[i].ID, rows[j].ID) })
			t, err := aclReadTables(p)
			if err != nil {
				return nil, err
			}
			have := make([]aclRule, len(rows))
			for i, row := range rows {
				if have[i], err = t.rule(row); err != nil {
					return nil, err
				}
			}
			want, err := aclPlanned(plan.Rules)
			if err != nil {
				return nil, err
			}
			// Keep the router's rules the plan has; then pair the rest for
			// updates, those blocking the same devices first.
			used := make([]bool, len(rows))
			var rest []aclRule
		plan:
			for _, w := range want {
				for i, h := range have {
					if !used[i] && h.key() == w.key() {
						used[i] = true
						continue plan
					}
				}
				rest = append(rest, w)
			}
			pair := make([]int, len(rest))
			for k := range pair {
				pair[k] = -1
			}
			for _, sameDevice := range []bool{true, false} {
				for k, w := range rest {
					if pair[k] >= 0 {
						continue
					}
					for i, h := range have {
						if !used[i] && (!sameDevice || h.device() == w.device()) {
							used[i], pair[k] = true, i
							break
						}
					}
				}
			}
			var creates, updates, deletes []client.Write
			for k, w := range rest {
				if i := pair[k]; i >= 0 {
					body, err := t.body(w, &rows[i], &have[i])
					if err != nil {
						return nil, err
					}
					updates = append(updates, client.Write{DB: dbRequest("update", "accesscontrol", body)})
					continue
				}
				body, err := t.body(w, nil, nil)
				if err != nil {
					return nil, err
				}
				creates = append(creates, client.Write{DB: dbRequest("create", "accesscontrol", body)})
			}
			for i, row := range rows {
				if !used[i] {
					deletes = append(deletes, client.Write{DB: map[string]any{
						"type": "edit", "to": "accesscontrol",
						"body": []map[string]any{{"id": fwID(row.ID), "type": "delete"}},
					}})
				}
			}
			return append(append(creates, updates...), deletes...), nil
		},
	}
}
