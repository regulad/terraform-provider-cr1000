// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Parental Controls (Devices > Parental Controls, chunks 5836 for the list
// and 2827 for a profile) lists cgi_parental.js's ROD
// parentalrules.parentalrules, each {uuid, enable, name, mac: [...], type,
// keyword: [...], website: [...], schedule_day, schedule_start,
// schedule_end}, and writes db.cgi's table parentalrule:
//
//   - create {name, description: "", type, mac, keyword, website,
//     schedule_type: "0", schedule_day, schedule_start, schedule_end,
//     enable: 1}, waiting 2 s (sendRule, 2827@11769);
//   - update the same with uuid and without enable, waiting 2 s;
//   - the list's switch, an update of multi_parentalrule, [{uuid, enable}]
//     with enable the number 1 or 0 (updateRuleEnable, 5836@9605);
//   - delete {uuid} (deleteRule, 5836@10468).
//
// type "0" is "Internet is always on" and "1" "Internet is always off"; the
// list shows a stored "2" as off too, and the editor writes it back as "1".
// "Always" is every day from 00:00 to 00:00 (sendRule), and the editor reads
// that back as Always (2827@15387). Names match /^[0-9A-Z!\-_.#']+$/i and
// are unique (validRule, 2827@10031); a device can be in one profile only,
// as the page offers no device another profile has (app.js@117960).
//
// HNP_Enable "1" means Verizon's Digital Secure Home manages parental
// controls from the Verizon Home app, and the page then allows no change at
// all (hnpEnabled, 5836@9529). This resource reads the profiles either way,
// and refuses any change while it is "1": at plan time, and again before
// writing.
const parentalPage = "parental"

// parentalAllDays is the schedule_day the page writes for Always.
const parentalAllDays = "Sun,Mon,Tue,Wed,Thu,Fri,Sat"

var parentalInternet = map[string]string{"on": "0", "off": "1"}

var (
	parentalName    = regexp.MustCompile(`^[0-9A-Za-z!\-_.#']+$`)
	parentalWebsite = regexp.MustCompile(`^[0-9A-Za-z*][0-9A-Za-z.\-*]+[0-9A-Za-z*]$`)
	parentalKeyword = regexp.MustCompile(`^[0-9A-Za-z]+$`)
	parentalHour    = regexp.MustCompile(`^([01][0-9]|2[0-3]):00$`)
)

var parentalScheduleType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"days":  types.SetType{ElemType: types.StringType},
	"start": types.StringType,
	"end":   types.StringType,
}}

var parentalProfileType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"enabled":  types.BoolType,
	"internet": types.StringType,
	"devices":  types.SetType{ElemType: types.StringType},
	"websites": types.SetType{ElemType: types.StringType},
	"keywords": types.SetType{ElemType: types.StringType},
	"schedule": parentalScheduleType,
}}

type parentalControlsModel struct {
	ID       types.String `tfsdk:"id"`
	Profiles types.Map    `tfsdk:"profiles"`
}

// parentalRow is a profile as the router lists it.
type parentalRow struct {
	UUID          fwText   `json:"uuid"`
	Enable        fwText   `json:"enable"`
	Name          string   `json:"name"`
	MAC           []string `json:"mac"`
	Type          fwText   `json:"type"`
	Keyword       []string `json:"keyword"`
	Website       []string `json:"website"`
	ScheduleDay   string   `json:"schedule_day"`
	ScheduleStart string   `json:"schedule_start"`
	ScheduleEnd   string   `json:"schedule_end"`
}

// parentalProfile is a profile as this resource compares and writes it.
type parentalProfile struct {
	Enabled                     bool
	Internet                    string // "on" or "off", or a stored type neither names
	Devices, Websites, Keywords []string
	Always                      bool
	Days                        []string // Sunday first
	Start, End                  string
}

func parentalSorted(s []string) []string {
	out := append([]string{}, s...)
	sort.Strings(out)
	return out
}

func parentalFromRow(r parentalRow) parentalProfile {
	pp := parentalProfile{
		Enabled:  string(r.Enable) != "0",
		Internet: string(r.Type),
		Devices:  parentalSorted(r.MAC),
		Websites: parentalSorted(r.Website),
		Keywords: parentalSorted(r.Keyword),
		Start:    r.ScheduleStart,
		End:      r.ScheduleEnd,
	}
	switch pp.Internet {
	case "0":
		pp.Internet = "on"
	case "1", "2":
		pp.Internet = "off"
	}
	var days []string
	for _, d := range strings.Split(r.ScheduleDay, ",") {
		if d = strings.TrimSpace(d); d != "" {
			days = append(days, d)
		}
	}
	pp.Days = sortDays(days)
	pp.Always = strings.Join(pp.Days, ",") == parentalAllDays && pp.Start == "00:00" && pp.End == "00:00"
	return pp
}

// sameContent reports whether two profiles hold the same, enable aside.
func (pp parentalProfile) sameContent(o parentalProfile) bool {
	eq := func(a, b []string) bool { return strings.Join(a, "\x00") == strings.Join(b, "\x00") }
	if pp.Internet != o.Internet || pp.Always != o.Always || !eq(pp.Devices, o.Devices) ||
		!eq(pp.Websites, o.Websites) || !eq(pp.Keywords, o.Keywords) {
		return false
	}
	return pp.Always || (eq(pp.Days, o.Days) && pp.Start == o.Start && pp.End == o.End)
}

func (pp parentalProfile) value() attr.Value {
	schedule := types.ObjectNull(parentalScheduleType.AttrTypes)
	if !pp.Always {
		schedule = types.ObjectValueMust(parentalScheduleType.AttrTypes, map[string]attr.Value{
			"days":  fwStringSet(pp.Days),
			"start": types.StringValue(pp.Start),
			"end":   types.StringValue(pp.End),
		})
	}
	return types.ObjectValueMust(parentalProfileType.AttrTypes, map[string]attr.Value{
		"enabled":  types.BoolValue(pp.Enabled),
		"internet": types.StringValue(pp.Internet),
		"devices":  fwStringSet(pp.Devices),
		"websites": fwStringSet(pp.Websites),
		"keywords": fwStringSet(pp.Keywords),
		"schedule": schedule,
	})
}

// body is the profile as sendRule sends it, without enable or uuid.
func (pp parentalProfile) body(name string) map[string]any {
	internet := pp.Internet
	if stored, ok := parentalInternet[internet]; ok {
		internet = stored
	}
	day, start, end := parentalAllDays, "00:00", "00:00"
	if !pp.Always {
		day, start, end = strings.Join(pp.Days, ","), pp.Start, pp.End
	}
	return map[string]any{
		"name": name, "description": "", "type": internet,
		"mac": pp.Devices, "keyword": pp.Keywords, "website": pp.Websites,
		"schedule_type": "0", "schedule_day": day, "schedule_start": start, "schedule_end": end,
	}
}

// parentalRows reads the profiles, by name.
func parentalRows(p pages) (map[string]parentalRow, error) {
	var table struct {
		Rules []parentalRow `json:"parentalrules"`
	}
	if err := p.rod(parentalPage, "parentalrules", &table); err != nil {
		return nil, err
	}
	rows := map[string]parentalRow{}
	for _, r := range table.Rules {
		if _, dup := rows[r.Name]; dup {
			return nil, fmt.Errorf("the router has two parental control profiles named %q", r.Name)
		}
		rows[r.Name] = r
	}
	return rows, nil
}

// parentalManagedElsewhere reports whether HNP_Enable is "1".
func parentalManagedElsewhere(p pages) bool {
	var hnp fwText
	return p.rod(parentalPage, "HNP_Enable", &hnp) == nil && hnp == "1"
}

// parentalElsewhere says why a change is refused, as an error's text.
const parentalElsewhere = "the router's parental controls are managed in the Verizon Home app (Digital Secure " +
	"Home; cgi_parental.js's HNP_Enable is 1), and while they are, the router's own interface allows no change to " +
	"them, nor does this resource. Make the configuration match what the router has (profiles = {} for none), or " +
	"change them in the app"

// parentalPlanned reads the planned profiles.
func parentalPlanned(profiles types.Map) (map[string]parentalProfile, error) {
	out := map[string]parentalProfile{}
	for name, v := range profiles.Elements() {
		obj, ok := v.(types.Object)
		if !ok || !fullyKnown(obj) {
			return nil, fmt.Errorf("profile %q isn't known", name)
		}
		a := obj.Attributes()
		enabled, _ := a["enabled"].(types.Bool)
		internet, _ := a["internet"].(types.String)
		devices, _ := fwStrings(a["devices"])
		websites, _ := fwStrings(a["websites"])
		keywords, _ := fwStrings(a["keywords"])
		pp := parentalProfile{
			Enabled: enabled.IsNull() || enabled.ValueBool(), Internet: internet.ValueString(),
			Devices: devices, Websites: websites, Keywords: keywords, Always: true,
		}
		if pp.Devices == nil {
			pp.Devices = []string{}
		}
		if pp.Websites == nil {
			pp.Websites = []string{}
		}
		if pp.Keywords == nil {
			pp.Keywords = []string{}
		}
		if s, ok := a["schedule"].(types.Object); ok && !s.IsNull() {
			sa := s.Attributes()
			days, _ := fwStrings(sa["days"])
			start, _ := sa["start"].(types.String)
			end, _ := sa["end"].(types.String)
			pp.Always, pp.Days, pp.Start, pp.End = false, sortDays(days), start.ValueString(), end.ValueString()
		}
		out[name] = pp
	}
	return out, nil
}

// parentalControlsResource is the singleton, with a plan check that reads
// the router: the singleton's own modifyPlan can neither read it nor fail.
type parentalControlsResource struct {
	*singleton[parentalControlsModel]
}

var _ resource.ResourceWithModifyPlan = parentalControlsResource{}

// NewParentalControlsResource returns `cr1000_parental_controls`.
func NewParentalControlsResource() resource.Resource {
	emptySet := types.SetValueMust(types.StringType, []attr.Value{})
	return parentalControlsResource{&singleton[parentalControlsModel]{
		name:  "parental_controls",
		what:  "the parental controls",
		pages: []string{parentalPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's parental control profiles, as Devices > Parental Controls lists " +
				"them: every one, so that a profile the configuration doesn't name is deleted, and `profiles = {}` " +
				"keeps the router without any, which is how parental controls are off. While the router's parental " +
				"controls are managed in the Verizon Home app (`HNP_Enable` 1), the router's interface allows no " +
				"change to them, and a plan that would change them fails. The router has one table: creating this " +
				"resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"profiles": schema.MapNestedAttribute{
					MarkdownDescription: "The profiles, by name: letters, digits and `!-_.#'`, unique, as the page requires.",
					Required:            true,
					Validators: []validator.Map{mapvalidator.KeysAre(stringvalidator.RegexMatches(parentalName,
						"must be letters, digits and !-_.#' only"))},
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether the profile is on (`enable`), as the list's switch sets it. " +
								"Defaults to `true`.",
							Optional: true,
							Computed: true,
							Default:  booldefault.StaticBool(true),
						},
						"internet": schema.StringAttribute{
							MarkdownDescription: "The profile's condition (`type`): `on`, Internet is always on, or " +
								"`off`, Internet is always off, during the schedule.",
							Required:   true,
							Validators: []validator.String{stringvalidator.OneOf(enumNames(parentalInternet)...)},
						},
						"devices": schema.SetAttribute{
							MarkdownDescription: "The devices, by MAC address in lower case, as the router's device list " +
								"gives them (`mac`): at least one, each in no other profile.",
							ElementType: types.StringType,
							Required:    true,
							Validators: []validator.Set{
								setvalidator.SizeAtLeast(1),
								setvalidator.ValueStringsAre(stringvalidator.RegexMatches(fwMACLower,
									"must be a MAC address in lower case, as aa:bb:cc:dd:ee:ff")),
							},
						},
						"websites": schema.SetAttribute{
							MarkdownDescription: "The websites the page adds as exceptions (`website`): at most 50 " +
								"host names, each 4 to 255 characters of letters, digits, `.`, `-` and `*`, starting " +
								"and ending with a letter, digit or `*`. Defaults to none.",
							ElementType: types.StringType,
							Optional:    true,
							Computed:    true,
							Default:     setdefault.StaticValue(emptySet),
							Validators: []validator.Set{
								setvalidator.SizeAtMost(50),
								setvalidator.ValueStringsAre(
									stringvalidator.LengthBetween(4, 255),
									stringvalidator.RegexMatches(parentalWebsite, "must be a website, not a web page's address"),
								),
							},
						},
						"keywords": schema.SetAttribute{
							MarkdownDescription: "The keywords the page adds as exceptions (`keyword`): at most 50, " +
								"each 1 to 255 letters and digits. Defaults to none.",
							ElementType: types.StringType,
							Optional:    true,
							Computed:    true,
							Default:     setdefault.StaticValue(emptySet),
							Validators: []validator.Set{
								setvalidator.SizeAtMost(50),
								setvalidator.ValueStringsAre(
									stringvalidator.LengthBetween(1, 255),
									stringvalidator.RegexMatches(parentalKeyword, "must be letters and digits only"),
								),
							},
						},
						"schedule": schema.SingleNestedAttribute{
							MarkdownDescription: "When the profile applies (`schedule_day`, `schedule_start` and " +
								"`schedule_end`). Unset is always, which the router keeps as every day from 00:00 to " +
								"00:00.",
							Optional: true,
							Attributes: map[string]schema.Attribute{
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
									MarkdownDescription: "The start, on the hour, as `HH:00` in 24-hour time.",
									Required:            true,
									Validators:          []validator.String{stringvalidator.RegexMatches(parentalHour, "must be HH:00")},
								},
								"end": schema.StringAttribute{
									MarkdownDescription: "The end, on the hour, as `HH:00` in 24-hour time.",
									Required:            true,
									Validators:          []validator.String{stringvalidator.RegexMatches(parentalHour, "must be HH:00")},
								},
							},
						},
					}},
				},
			},
		},
		validate: parentalValidate,
		read: func(p pages, prior *parentalControlsModel) (*parentalControlsModel, error) {
			rows, err := parentalRows(p)
			if err != nil {
				return nil, err
			}
			profiles := map[string]attr.Value{}
			for name, r := range rows {
				profiles[name] = parentalFromRow(r).value()
			}
			return &parentalControlsModel{ID: keepID(prior.ID), Profiles: types.MapValueMust(parentalProfileType, profiles)}, nil
		},
		writes: func(p pages, plan, _, _ *parentalControlsModel) ([]client.Write, error) {
			rows, err := parentalRows(p)
			if err != nil {
				return nil, err
			}
			want, err := parentalPlanned(plan.Profiles)
			if err != nil {
				return nil, err
			}
			// Deletes first, then updates, then creates, so that a device
			// moving between profiles is freed before it is taken.
			var deletes, updates, toggles, creates []client.Write
			for _, name := range sortedNames(rows) {
				if _, ok := want[name]; !ok {
					deletes = append(deletes, client.Write{DB: dbRequest("delete", "parentalrule",
						map[string]any{"uuid": string(rows[name].UUID)})})
				}
			}
			for _, name := range sortedNames(want) {
				w := want[name]
				row, ok := rows[name]
				if !ok {
					// The page creates a profile with enable 1, and turns it
					// off from the list once the router has given it a uuid;
					// this resource can't learn the uuid between requests, so
					// it creates a profile planned off with enable 0.
					body := w.body(name)
					body["enable"] = map[bool]int{true: 1, false: 0}[w.Enabled]
					creates = append(creates, client.Write{DB: dbRequest("create", "parentalrule", body), Wait: 2 * time.Second})
					continue
				}
				have := parentalFromRow(row)
				if !have.sameContent(w) {
					body := w.body(name)
					body["uuid"] = string(row.UUID)
					updates = append(updates, client.Write{DB: dbRequest("update", "parentalrule", body), Wait: 2 * time.Second})
				}
				if have.Enabled != w.Enabled {
					toggles = append(toggles, client.Write{DB: dbRequest("update", "multi_parentalrule", []map[string]any{
						{"uuid": string(row.UUID), "enable": map[bool]int{true: 1, false: 0}[w.Enabled]},
					})})
				}
			}
			ws := append(append(append(deletes, updates...), toggles...), creates...)
			if len(ws) > 0 && parentalManagedElsewhere(p) {
				return nil, errors.New(parentalElsewhere)
			}
			return ws, nil
		},
	}}
}

// parentalValidate checks what the page refuses: a device in two profiles,
// and a schedule that is Always written out, which reads back as unset.
func parentalValidate(config *parentalControlsModel, diags *diag.Diagnostics) {
	if !fwKnown(config.Profiles) {
		return
	}
	owner := map[string]string{}
	for _, name := range sortedNames(config.Profiles.Elements()) {
		obj, ok := config.Profiles.Elements()[name].(types.Object)
		if !ok || !fwKnown(obj) {
			continue
		}
		at := path.Root("profiles").AtMapKey(name)
		a := obj.Attributes()
		if devices, ok := fwStrings(a["devices"]); ok {
			for _, mac := range devices {
				if other, taken := owner[mac]; taken {
					diags.AddAttributeError(at.AtName("devices"), "A device is in two profiles",
						fmt.Sprintf("Device %s is in profiles %q and %q; a device can be in one profile only.", mac, other, name))
				}
				owner[mac] = name
			}
		}
		s, ok := a["schedule"].(types.Object)
		if !ok || !fwKnown(s) {
			continue
		}
		days, okDays := fwStrings(s.Attributes()["days"])
		start, _ := s.Attributes()["start"].(types.String)
		end, _ := s.Attributes()["end"].(types.String)
		if okDays && fwKnown(start) && fwKnown(end) && strings.Join(sortDays(days), ",") == parentalAllDays &&
			start.ValueString() == "00:00" && end.ValueString() == "00:00" {
			diags.AddAttributeError(at.AtName("schedule"), "A schedule of always",
				"Every day from 00:00 to 00:00 is how the router keeps Always: leave schedule unset instead.")
		}
	}
}

// ModifyPlan fails a plan that would change the profiles while the router's
// parental controls are managed in the Verizon Home app. It reads the router
// only when the plan changes the profiles, or adopts them.
func (r parentalControlsResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	r.singleton.ModifyPlan(ctx, req, resp)
	if resp.Diagnostics.HasError() || req.Plan.Raw.IsNull() || r.client == nil {
		return
	}
	var plan parentalControlsModel
	resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !req.State.Raw.IsNull() {
		var state parentalControlsModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() || plan.Profiles.Equal(state.Profiles) {
			return
		}
	}
	r.session(ctx, &resp.Diagnostics, func(s *client.Session) {
		p, err := readPages(ctx, s, r.pages)
		if err != nil {
			resp.Diagnostics.AddError("Reading "+r.what, err.Error())
			return
		}
		if !parentalManagedElsewhere(p) {
			return
		}
		have, err := r.read(p, &plan)
		if err != nil {
			resp.Diagnostics.AddError("Reading "+r.what, err.Error())
			return
		}
		if !have.Profiles.Equal(plan.Profiles) {
			resp.Diagnostics.AddAttributeError(path.Root("profiles"), "Parental controls are managed elsewhere",
				"T"+parentalElsewhere[1:]+".")
		}
	})
}
