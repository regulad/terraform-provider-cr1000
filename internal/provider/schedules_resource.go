// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Scheduler Rules (Security & Firewall > Scheduler Rules, chunks 5958 and
// 5930) lists cgi_scheduler.js's ROD schedulerules.schedulerules, each
// {id, name, type, schedules: [{day: "Mon,Tue", times: [{start, end}]}]},
// and writes db.cgi's table schedulerule one rule per request: create
// {name, type, schedules}, update the whole rule with its id, delete {id}.
// type "1" makes the rule active during its times, "0" inactive. Names are
// unique, and the interface finds a rule's id by its name, as this resource
// does.
const schedulerPage = "scheduler"

// weekdays are the day names a schedule holds, in the interface's order.
var weekdays = []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"}

var clockTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

var schedulePeriodType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"days":  types.SetType{ElemType: types.StringType},
	"start": types.StringType,
	"end":   types.StringType,
}}

var scheduleRuleType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"active":  types.BoolType,
	"periods": types.ListType{ElemType: schedulePeriodType},
}}

type schedulesModel struct {
	ID    types.String `tfsdk:"id"`
	Rules types.Map    `tfsdk:"rules"`
}

type scheduleRuleModel struct {
	Active  types.Bool `tfsdk:"active"`
	Periods types.List `tfsdk:"periods"`
}

type schedulePeriodModel struct {
	Days  types.Set    `tfsdk:"days"`
	Start types.String `tfsdk:"start"`
	End   types.String `tfsdk:"end"`
}

// scheduleRow is a schedule rule as the router stores it.
type scheduleRow struct {
	ID        json.Number     `json:"id"`
	Name      string          `json:"name"`
	Type      json.RawMessage `json:"type"`
	Schedules []struct {
		Day   string `json:"day"`
		Times []struct {
			Start string `json:"start"`
			End   string `json:"end"`
		} `json:"times"`
	} `json:"schedules"`
}

// schedulePeriod is one day set and time span, the unit this resource
// compares rules by: a router entry of several times reads as one period per
// time.
type schedulePeriod struct {
	Days       []string
	Start, End string
}

// sortDays orders days as the interface joins them, Sunday first.
func sortDays(days []string) []string {
	out := append([]string(nil), days...)
	sort.Slice(out, func(i, j int) bool { return dayIndex(out[i]) < dayIndex(out[j]) })
	return out
}

func dayIndex(d string) int {
	for i, w := range weekdays {
		if w == d {
			return i
		}
	}
	return len(weekdays)
}

// active reads type, which the router keeps as "1" or 1.
func (r scheduleRow) active() bool {
	return strings.Trim(string(r.Type), `"`) == "1"
}

func (r scheduleRow) periods() []schedulePeriod {
	var out []schedulePeriod
	for _, s := range r.Schedules {
		days := sortDays(strings.Split(s.Day, ","))
		for _, t := range s.Times {
			out = append(out, schedulePeriod{Days: days, Start: t.Start, End: t.End})
		}
	}
	return out
}

// readScheduleRows reads the schedule table from page, keyed by name.
func readScheduleRows(p pages, page string) (map[string]scheduleRow, error) {
	var table struct {
		Rules []scheduleRow `json:"schedulerules"`
	}
	if err := p.rod(page, "schedulerules", &table); err != nil {
		return nil, err
	}
	rows := map[string]scheduleRow{}
	for _, r := range table.Rules {
		if _, dup := rows[r.Name]; dup {
			return nil, fmt.Errorf("the router has two schedule rules named %q", r.Name)
		}
		rows[r.Name] = r
	}
	return rows, nil
}

// NewSchedulesResource returns `cr1000_schedules`.
func NewSchedulesResource() resource.Resource {
	return &singleton[schedulesModel]{
		name:  "schedules",
		what:  "the schedule rules",
		pages: []string{schedulerPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's schedule rules, as Security & Firewall > Scheduler Rules lists them: " +
				"every one, so that a rule the configuration doesn't name is deleted, and `rules = {}` keeps the router " +
				"without any. Port forwarding, pinholes, port triggering and access control name a rule to follow. " +
				"The router has one table: creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"rules": schema.MapNestedAttribute{
					MarkdownDescription: "The rules, by name: 1 to 64 characters, unique, as the interface requires.",
					Required:            true,
					Validators:          []validator.Map{mapvalidator.KeysAre(stringvalidator.LengthBetween(1, 64))},
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"active": schema.BoolAttribute{
							MarkdownDescription: "Whether what follows the rule is active during its periods (`true`) or inactive during them (`false`).",
							Required:            true,
						},
						"periods": schema.ListNestedAttribute{
							MarkdownDescription: "The periods. A period whose end is not after its start runs into the next day.",
							Required:            true,
							Validators:          []validator.List{listvalidator.SizeAtLeast(1)},
							NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
								"days": schema.SetAttribute{
									MarkdownDescription: "The days: " + quoted(weekdays) + ".",
									ElementType:         types.StringType,
									Required:            true,
									Validators: []validator.Set{
										setvalidator.SizeAtLeast(1),
										setvalidator.ValueStringsAre(stringvalidator.OneOf(weekdays...)),
									},
								},
								"start": schema.StringAttribute{
									MarkdownDescription: "The start, as `HH:MM` in 24-hour time.",
									Required:            true,
									Validators:          []validator.String{stringvalidator.RegexMatches(clockTime, "must be HH:MM")},
								},
								"end": schema.StringAttribute{
									MarkdownDescription: "The end, as `HH:MM` in 24-hour time.",
									Required:            true,
									Validators:          []validator.String{stringvalidator.RegexMatches(clockTime, "must be HH:MM")},
								},
							}},
						},
					}},
				},
			},
		},
		read: func(p pages, prior *schedulesModel) (*schedulesModel, error) {
			rows, err := readScheduleRows(p, schedulerPage)
			if err != nil {
				return nil, err
			}
			rules := map[string]attr.Value{}
			for name, row := range rows {
				var periods []attr.Value
				for _, sp := range row.periods() {
					days := make([]attr.Value, len(sp.Days))
					for i, d := range sp.Days {
						days[i] = types.StringValue(d)
					}
					periods = append(periods, types.ObjectValueMust(schedulePeriodType.AttrTypes, map[string]attr.Value{
						"days":  types.SetValueMust(types.StringType, days),
						"start": types.StringValue(sp.Start),
						"end":   types.StringValue(sp.End),
					}))
				}
				rules[name] = types.ObjectValueMust(scheduleRuleType.AttrTypes, map[string]attr.Value{
					"active":  types.BoolValue(row.active()),
					"periods": types.ListValueMust(schedulePeriodType, periods),
				})
			}
			return &schedulesModel{ID: keepID(prior.ID), Rules: types.MapValueMust(scheduleRuleType, rules)}, nil
		},
		writes: func(p pages, plan, _, _ *schedulesModel) ([]client.Write, error) {
			rows, err := readScheduleRows(p, schedulerPage)
			if err != nil {
				return nil, err
			}
			want, err := plannedSchedules(plan.Rules)
			if err != nil {
				return nil, err
			}
			var creates, updates, deletes []client.Write
			for _, name := range sortedNames(want) {
				rule := want[name]
				body := map[string]any{"name": name, "type": map[bool]string{true: "1", false: "0"}[rule.active], "schedules": rule.entries()}
				row, ok := rows[name]
				switch {
				case !ok:
					creates = append(creates, client.Write{DB: dbRequest("create", "schedulerule", body), Wait: time.Second})
				case row.active() != rule.active || !samePeriods(row.periods(), rule.periods):
					body["id"] = row.ID
					updates = append(updates, client.Write{DB: dbRequest("update", "schedulerule", body), Wait: time.Second})
				}
			}
			for _, name := range sortedNames(rows) {
				if _, ok := want[name]; !ok {
					deletes = append(deletes, client.Write{
						DB: dbRequest("delete", "schedulerule", map[string]any{"id": rows[name].ID}), Wait: time.Second,
					})
				}
			}
			return append(append(creates, updates...), deletes...), nil
		},
	}
}

// dbRequest is a rule table's single-object request: {type, to, body}.
func dbRequest(op, to string, body any) map[string]any {
	return map[string]any{"type": op, "to": to, "body": body}
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

type plannedSchedule struct {
	active  bool
	periods []schedulePeriod
}

// entries are a rule's schedules as the router stores them: one entry per
// period, as the Scheduler Rules editor writes them.
func (s plannedSchedule) entries() []map[string]any {
	out := make([]map[string]any, len(s.periods))
	for i, sp := range s.periods {
		out[i] = map[string]any{
			"day":   strings.Join(sp.Days, ","),
			"times": []map[string]string{{"start": sp.Start, "end": sp.End}},
		}
	}
	return out
}

func plannedSchedules(rules types.Map) (map[string]plannedSchedule, error) {
	ctx := context.Background()
	var m map[string]scheduleRuleModel
	if diags := rules.ElementsAs(ctx, &m, false); diags.HasError() {
		return nil, fmt.Errorf("reading the planned rules: %v", diags)
	}
	out := map[string]plannedSchedule{}
	for name, r := range m {
		var periods []schedulePeriodModel
		if diags := r.Periods.ElementsAs(ctx, &periods, false); diags.HasError() {
			return nil, fmt.Errorf("reading rule %q's periods: %v", name, diags)
		}
		ps := plannedSchedule{active: r.Active.ValueBool()}
		for _, sp := range periods {
			var days []string
			if diags := sp.Days.ElementsAs(ctx, &days, false); diags.HasError() {
				return nil, fmt.Errorf("reading rule %q's days: %v", name, diags)
			}
			ps.periods = append(ps.periods, schedulePeriod{Days: sortDays(days), Start: sp.Start.ValueString(), End: sp.End.ValueString()})
		}
		out[name] = ps
	}
	return out, nil
}

func samePeriods(a, b []schedulePeriod) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Start != b[i].Start || a[i].End != b[i].End || strings.Join(a[i].Days, ",") != strings.Join(b[i].Days, ",") {
			return false
		}
	}
	return true
}
