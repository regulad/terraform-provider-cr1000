// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Dynamic DNS page (Network Settings > Dynamic DNS, chunk 548) edits
// cgi_dynamic_dns.js's entries, in slots n 0 to 9 (maxNumDynamicDDNS):
// ddns_enable<n>, ddns_service<n>, ddns_username<n>, ddns_password<n>,
// ddns_hostname<n>, ddns_ssl<n>, and the status the router writes,
// ddns_lookup_hostname<n>, ddns_updateStatus<n> and ddns_lastUpdate<n>. Its
// saves send no action and wait 5 s (spec 5.4, 5.5):
//
//   - Add writes the first slot whose username is empty, with ddns_enable
//     "1"; edit rewrites its slot, keeping ddns_enable. Both blank the status.
//   - Remove shifts every following entry down a slot, up to the first slot
//     whose username is empty, then blanks the last slot it moved from and
//     sets its ddns_enable to "0" (removeDymanicDnsRule).
//
// This resource makes the page's removes, then its edits, then its adds, on a
// copy of the page's settings, and sends the result in one save, as the page
// would after several such edits. The page sends the password as it reads it,
// in plain text; it is the only secret, and moves with its entry when entries
// shift.
const dynamicDNSPage = "dynamic_dns"

const ddnsSlots = 10 // maxNumDynamicDDNS

// ddnsFields are an entry's keys, in the order removeDymanicDnsRule copies
// them.
var ddnsFields = []string{
	"ddns_enable", "ddns_service", "ddns_username", "ddns_password", "ddns_hostname", "ddns_ssl",
	"ddns_lookup_hostname", "ddns_updateStatus", "ddns_lastUpdate",
}

// ddnsServices is the Provider select's options, by the names the page's
// dnsProviderList gives them, to the stored values (548.6d96f752.js@3334).
var ddnsServices = map[string]string{
	"changeip": "changeip.com",
	"dyndns":   "dyn.com",
	"easydns":  "easydns.com",
	"noip":     "no-ip.com",
}

// ddnsHostName is the page's one check, isValidDNS (548.6d96f752.js@12246),
// besides its labels' length.
var ddnsHostName = regexp.MustCompile(`^(([a-zA-Z0-9]|[a-zA-Z0-9][a-zA-Z0-9\-_]*[a-zA-Z0-9])\.)*([A-Za-z0-9]|[A-Za-z0-9][A-Za-z0-9\-_]*[A-Za-z0-9])$`)

var dynamicDNSEntryType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"service":             types.StringType,
	"user_name":           types.StringType,
	"ssl":                 types.BoolType,
	"password_wo":         types.StringType,
	"password_wo_version": types.Int64Type,
}}

type dynamicDNSModel struct {
	ID      types.String `tfsdk:"id"`
	Entries types.Map    `tfsdk:"entries"`
}

type dynamicDNSEntryModel struct {
	Service           types.String `tfsdk:"service"`
	UserName          types.String `tfsdk:"user_name"`
	SSL               types.Bool   `tfsdk:"ssl"`
	PasswordWO        types.String `tfsdk:"password_wo"`
	PasswordWOVersion types.Int64  `tfsdk:"password_wo_version"`
}

// ddnsKey is an entry's key in slot n.
func ddnsKey(field string, n int) string { return slotKey("ddns_"+field, n) }

// ddnsUsed reports whether slot n holds an entry: a username, host name or
// provider. The page also lists a slot whose only value is a password; this
// resource doesn't, as such a slot names nothing a configuration could, and
// whether the router keeps a password in unused slots is unknown.
func ddnsUsed(get func(string) string, n int) bool {
	return get(ddnsKey("username", n)) != "" || get(ddnsKey("hostname", n)) != "" || get(ddnsKey("service", n)) != ""
}

// ddnsSlotsByHost are the slots holding entries, by host name.
func ddnsSlotsByHost(get func(string) string) (map[string]int, error) {
	out := map[string]int{}
	for n := range ddnsSlots {
		if !ddnsUsed(get, n) {
			continue
		}
		host := get(ddnsKey("hostname", n))
		if _, dup := out[host]; dup {
			return nil, fmt.Errorf("the router has two dynamic DNS entries for host name %q", host)
		}
		out[host] = n
	}
	return out, nil
}

func ddnsEntries(m types.Map) (map[string]dynamicDNSEntryModel, error) {
	out := map[string]dynamicDNSEntryModel{}
	if m.IsNull() || m.IsUnknown() {
		return out, nil
	}
	if diags := m.ElementsAs(context.Background(), &out, false); diags.HasError() {
		return nil, fmt.Errorf("reading the entries: %v", diags)
	}
	return out, nil
}

// ddnsSave is the page's saveButton for slot n (spec 5.4).
func ddnsSave(st *slotStore, n int, enable, host string, e dynamicDNSEntryModel, password string) {
	st.set(ddnsKey("enable", n), enable)
	st.set(ddnsKey("ssl", n), map[bool]string{true: "1", false: "0"}[e.SSL.ValueBool()])
	st.set(ddnsKey("hostname", n), host)
	st.set(ddnsKey("username", n), e.UserName.ValueString())
	st.set(ddnsKey("password", n), password)
	st.set(ddnsKey("service", n), ddnsServices[e.Service.ValueString()])
	st.set(ddnsKey("lookup_hostname", n), "")
	st.set(ddnsKey("updateStatus", n), "")
	st.set(ddnsKey("lastUpdate", n), "")
}

// ddnsRemove is the page's removeDymanicDnsRule for slot t (spec 5.5).
func ddnsRemove(st *slotStore, t int) {
	e := t
	for ; e < ddnsSlots-1; e++ {
		s := e + 1
		if st.get(ddnsKey("username", s)) == "" {
			break
		}
		for _, f := range ddnsFields {
			st.set(slotKey(f, e), st.get(slotKey(f, s)))
		}
	}
	for _, f := range ddnsFields {
		st.set(slotKey(f, e), "")
	}
	st.set(ddnsKey("enable", e), "0")
}

// NewDynamicDNSResource returns `cr1000_dynamic_dns`.
func NewDynamicDNSResource() resource.Resource {
	return &singleton[dynamicDNSModel]{
		name:  "dynamic_dns",
		what:  "the dynamic DNS entries",
		pages: []string{dynamicDNSPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's dynamic DNS entries, as Network Settings > Dynamic DNS lists them: every " +
				"one, so that an entry the configuration doesn't name is removed, and `entries = {}` keeps the router " +
				"without any. The router has one list: creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"entries": schema.MapNestedAttribute{
					MarkdownDescription: "The entries, at most 10, by the host name each updates (`ddns_hostname<n>`): " +
						"labels of letters, digits, `-` and `_`, each starting and ending with a letter or digit and at " +
						"most 63 characters, as the page requires.",
					Required: true,
					Validators: []validator.Map{
						mapvalidator.SizeAtMost(ddnsSlots),
						mapvalidator.KeysAre(stringCheck{
							description: "a host name as the page's isValidDNS takes it",
							check: func(s string) error {
								if !ddnsHostName.MatchString(s) {
									return fmt.Errorf("%q is not a host name the page takes", s)
								}
								for _, label := range strings.Split(s, ".") {
									if len(label) > 63 {
										return fmt.Errorf("%q has a label longer than 63 characters", s)
									}
								}
								return nil
							},
						}),
					},
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"service": schema.StringAttribute{
							MarkdownDescription: "The provider (`ddns_service<n>`): " + quoted(enumNames(ddnsServices)) +
								", the page's changeip.com, dyndns.com, easydns.com and no-ip.com.",
							Required:   true,
							Validators: []validator.String{stringvalidator.OneOf(enumNames(ddnsServices)...)},
						},
						"user_name": schema.StringAttribute{
							MarkdownDescription: "The username at the provider (`ddns_username<n>`). The page leaves it " +
								"unchecked, but takes a slot with an empty username as free, so it is required here.",
							Required:   true,
							Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"ssl": schema.BoolAttribute{
							MarkdownDescription: "Whether updates use SSL (`ddns_ssl<n>`): `true` unless set, as the page's " +
								"form starts a new entry.",
							Optional: true,
							Computed: true,
							Default:  booldefault.StaticBool(true),
						},
						"password_wo": writeOnlyString("password_wo",
							"The password at the provider (`ddns_password<n>`). Unset, a new entry is saved without one."),
						"password_wo_version": versionAttribute("password_wo"),
					}},
				},
			},
		},
		read: func(p pages, prior *dynamicDNSModel) (*dynamicDNSModel, error) {
			get := func(k string) string { return p.value(dynamicDNSPage, k) }
			slots, err := ddnsSlotsByHost(get)
			if err != nil {
				return nil, err
			}
			before, err := ddnsEntries(prior.Entries)
			if err != nil {
				return nil, err
			}
			entries := map[string]attr.Value{}
			for host, n := range slots {
				version := types.Int64Null()
				if b, ok := before[host]; ok {
					version = b.PasswordWOVersion
				}
				entries[host] = types.ObjectValueMust(dynamicDNSEntryType.AttrTypes, map[string]attr.Value{
					"service":             p.enumValue(dynamicDNSPage, ddnsKey("service", n), ddnsServices),
					"user_name":           p.stringValue(dynamicDNSPage, ddnsKey("username", n)),
					"ssl":                 p.flagValue(dynamicDNSPage, ddnsKey("ssl", n)),
					"password_wo":         types.StringNull(),
					"password_wo_version": version,
				})
			}
			return &dynamicDNSModel{ID: keepID(prior.ID), Entries: types.MapValueMust(dynamicDNSEntryType, entries)}, nil
		},
		writes: func(p pages, plan, state, config *dynamicDNSModel) ([]client.Write, error) {
			want, err := ddnsEntries(plan.Entries)
			if err != nil {
				return nil, err
			}
			given, err := ddnsEntries(config.Entries)
			if err != nil {
				return nil, err
			}
			before := map[string]dynamicDNSEntryModel{}
			if state != nil {
				if before, err = ddnsEntries(state.Entries); err != nil {
					return nil, err
				}
			}
			st := newSlotStore(p, dynamicDNSPage)
			if _, err := ddnsSlotsByHost(st.get); err != nil {
				return nil, err
			}
			// Removes, from the last slot down.
			for n := ddnsSlots - 1; n >= 0; n-- {
				if _, ok := want[st.get(ddnsKey("hostname", n))]; ddnsUsed(st.get, n) && !ok {
					ddnsRemove(st, n)
				}
			}
			// Edits, of the entries whose settings or password change.
			slots, err := ddnsSlotsByHost(st.get)
			if err != nil {
				return nil, err
			}
			for _, host := range sortedNames(want) {
				n, ok := slots[host]
				if !ok {
					continue
				}
				e := want[host]
				password := st.get(ddnsKey("password", n))
				prior, existed := before[host]
				if writeOnlyDue(given[host].PasswordWO, e.PasswordWOVersion, prior.PasswordWOVersion, !existed) {
					password = given[host].PasswordWO.ValueString()
				}
				if st.get(ddnsKey("service", n)) != ddnsServices[e.Service.ValueString()] ||
					st.get(ddnsKey("username", n)) != e.UserName.ValueString() ||
					st.get(ddnsKey("ssl", n)) != map[bool]string{true: "1", false: "0"}[e.SSL.ValueBool()] ||
					st.get(ddnsKey("password", n)) != password {
					ddnsSave(st, n, st.get(ddnsKey("enable", n)), host, e, password)
				}
			}
			// Adds, each to the first slot whose username is empty.
			for _, host := range sortedNames(want) {
				if _, ok := slots[host]; ok {
					continue
				}
				slot := -1
				for n := range ddnsSlots {
					if k := ddnsKey("username", n); st.has(k) && st.get(k) == "" {
						slot = n
						break
					}
				}
				if slot < 0 {
					return nil, fmt.Errorf("the router has no free dynamic DNS slot for %s: it holds at most %d entries", host, ddnsSlots)
				}
				password := ""
				if pw := given[host].PasswordWO; !pw.IsNull() && !pw.IsUnknown() {
					password = pw.ValueString()
				}
				ddnsSave(st, slot, "1", host, want[host], password)
			}
			changes := st.changes()
			if len(changes) == 0 {
				return nil, nil
			}
			return []client.Write{{Changes: changes, Wait: 5 * time.Second}}, nil
		},
	}
}
