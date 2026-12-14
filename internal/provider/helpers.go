// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// clientFrom returns the client a resource was configured with.
func clientFrom(data any, diags *diag.Diagnostics) *client.Client {
	if data == nil {
		return nil // The provider isn't configured yet.
	}
	c, ok := data.(*client.Client)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("Expected *client.Client, got %T.", data))
		return nil
	}
	return c
}

// pages are the data pages a resource has read, by name: cgi_<name>.js.
type pages map[string]*client.Page

func readPages(ctx context.Context, s *client.Session, names []string) (pages, error) {
	p := pages{}
	for _, name := range names {
		page, err := s.Page(ctx, name)
		if err != nil {
			return nil, err
		}
		p[name] = page
	}
	return p, nil
}

// has reports whether a page has a setting.
func (p pages) has(page, key string) bool {
	pg, ok := p[page]
	if !ok {
		return false
	}
	_, ok = pg.Cfg[key]
	return ok
}

// value is a setting's value, "" when the page hasn't it.
func (p pages) value(page, key string) string {
	if pg, ok := p[page]; ok {
		return pg.Cfg[key].Value
	}
	return ""
}

// rod decodes a page's read-only value into v.
func (p pages) rod(page, key string, v any) error {
	pg, ok := p[page]
	if !ok {
		return fmt.Errorf("cgi_%s.js wasn't read", page)
	}
	if err := pg.DecodeROD(key, v); err != nil {
		return fmt.Errorf("cgi_%s.js: %w", page, err)
	}
	return nil
}

// Decoders: each is null when the page hasn't the setting.

// flagValue is a setting of "1" for on and "0" for off.
func (p pages) flagValue(page, key string) types.Bool {
	if !p.has(page, key) {
		return types.BoolNull()
	}
	return types.BoolValue(p.value(page, key) == "1")
}

// invertedValue is a setting of "0" for on and "1" for off, as the router
// stores those its pages show as a box that blocks or hides when unticked.
func (p pages) invertedValue(page, key string) types.Bool {
	if !p.has(page, key) {
		return types.BoolNull()
	}
	return types.BoolValue(p.value(page, key) != "1")
}

func (p pages) stringValue(page, key string) types.String {
	if !p.has(page, key) {
		return types.StringNull()
	}
	return types.StringValue(p.value(page, key))
}

// int64Value is a decimal setting, null when empty.
func (p pages) int64Value(page, key string) (types.Int64, error) {
	v := p.value(page, key)
	if !p.has(page, key) || v == "" {
		return types.Int64Null(), nil
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil {
		return types.Int64Null(), fmt.Errorf("cgi_%s.js: %s isn't a number: %q", page, key, v)
	}
	return types.Int64Value(n), nil
}

// enumValue maps a setting through m, attribute value -> stored value. A
// stored value m doesn't name reads as stored.
func (p pages) enumValue(page, key string, m map[string]string) types.String {
	if !p.has(page, key) {
		return types.StringNull()
	}
	v := p.value(page, key)
	for name, stored := range m {
		if stored == v {
			return types.StringValue(name)
		}
	}
	return types.StringValue(v)
}

// enumNames are m's attribute values, sorted, for a OneOf validator and docs.
func enumNames(m map[string]string) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// quoted is names as a Markdown list of code spans.
func quoted(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = "`" + n + "`"
	}
	return strings.Join(q, ", ")
}

// A changeSet collects the settings a write changes, leaving out each whose
// value the router already has, as the interface's diffCfg does.
type changeSet struct {
	p   pages
	out []client.Change
}

func newChanges(p pages) *changeSet { return &changeSet{p: p} }

// set changes a setting to v unless the router has it. A setting the page
// hasn't is kept, so that the write fails naming it.
func (c *changeSet) set(page, key, v string) {
	if c.p.has(page, key) && c.p.value(page, key) == v {
		return
	}
	for i, ch := range c.out {
		if ch.Page == page && ch.Key == key {
			c.out[i].Value = v
			return
		}
	}
	c.out = append(c.out, client.Change{Page: page, Key: key, Value: v})
}

func (c *changeSet) str(page, key string, v types.String) {
	if !v.IsUnknown() && !v.IsNull() {
		c.set(page, key, v.ValueString())
	}
}

func (c *changeSet) flag(page, key string, v types.Bool) {
	if !v.IsUnknown() && !v.IsNull() {
		c.set(page, key, map[bool]string{true: "1", false: "0"}[v.ValueBool()])
	}
}

func (c *changeSet) inverted(page, key string, v types.Bool) {
	if !v.IsUnknown() && !v.IsNull() {
		c.set(page, key, map[bool]string{true: "0", false: "1"}[v.ValueBool()])
	}
}

func (c *changeSet) int64(page, key string, v types.Int64) {
	if !v.IsUnknown() && !v.IsNull() {
		c.set(page, key, strconv.FormatInt(v.ValueInt64(), 10))
	}
}

// enum changes a setting to m's stored value for v.
func (c *changeSet) enum(page, key string, v types.String, m map[string]string) {
	if v.IsUnknown() || v.IsNull() {
		return
	}
	if stored, ok := m[v.ValueString()]; ok {
		c.set(page, key, stored)
	} else {
		c.set(page, key, v.ValueString())
	}
}

// changed reports whether the set changes any of keys, on any page.
func (c *changeSet) changed(keys ...string) bool {
	for _, ch := range c.out {
		for _, k := range keys {
			if ch.Key == k {
				return true
			}
		}
	}
	return false
}

func (c *changeSet) empty() bool { return len(c.out) == 0 }

// list returns the changes and empties the set, for one write of several.
func (c *changeSet) list() []client.Change {
	out := c.out
	c.out = nil
	return out
}

// Schema helpers.

// storedBool is an optional setting left as the router has it when unset.
func storedBool(description string) schema.BoolAttribute {
	return schema.BoolAttribute{
		MarkdownDescription: description,
		Optional:            true,
		Computed:            true,
		PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
	}
}

// storedString is an optional setting left as the router has it when unset.
func storedString(description string, validators ...validator.String) schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: description,
		Optional:            true,
		Computed:            true,
		Validators:          validators,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

// storedInt64 is an optional setting left as the router has it when unset.
func storedInt64(description string, validators ...validator.Int64) schema.Int64Attribute {
	return schema.Int64Attribute{
		MarkdownDescription: description,
		Optional:            true,
		Computed:            true,
		Validators:          validators,
		PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
	}
}

// writeOnlyString is a secret the router is given and never read back into
// state, named name (such as passphrase_wo), and written when name_version
// changes.
func writeOnlyString(name, description string, validators ...validator.String) schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: description + " Write-only: it never reaches state. It is written when the resource is " +
			"created or `" + name + "_version` changes, and only if the router's differs.",
		Optional:   true,
		Sensitive:  true,
		WriteOnly:  true,
		Validators: validators,
	}
}

// versionAttribute triggers the write of the write-only attribute of.
func versionAttribute(of string) schema.Int64Attribute {
	return schema.Int64Attribute{
		MarkdownDescription: "Any number; changing it writes `" + of + "`.",
		Optional:            true,
	}
}

// writeOnlyDue reports whether a write-only value is to be written: given in
// the configuration, and either creating or with its version changed.
func writeOnlyDue(config types.String, plan, state types.Int64, creating bool) bool {
	if config.IsNull() || config.IsUnknown() {
		return false
	}
	return creating || !plan.Equal(state)
}

// A mismatch is a planned value the router doesn't have after a write.
type mismatch struct {
	path      path.Path
	want, got string
}

// mismatches compares each known value of plan, a model, with out's.
func mismatches(plan, out any) []mismatch {
	var found []mismatch
	pv, ov := reflect.ValueOf(plan).Elem(), reflect.ValueOf(out).Elem()
	for i := range pv.NumField() {
		tag := pv.Type().Field(i).Tag.Get("tfsdk")
		p, ok1 := pv.Field(i).Interface().(attr.Value)
		o, ok2 := ov.Field(i).Interface().(attr.Value)
		if tag == "" || tag == "id" || !ok1 || !ok2 {
			continue
		}
		compare(path.Root(tag), p, o, &found)
	}
	return found
}

func compare(at path.Path, p, o attr.Value, found *[]mismatch) {
	if p.IsNull() || p.IsUnknown() {
		return
	}
	switch pv := p.(type) {
	case types.Object:
		if ov, ok := o.(types.Object); ok && !ov.IsNull() {
			oa := ov.Attributes()
			for name, child := range pv.Attributes() {
				if oc, ok := oa[name]; ok {
					compare(at.AtName(name), child, oc, found)
				}
			}
			return
		}
	case types.Map:
		if ov, ok := o.(types.Map); ok && !ov.IsNull() && len(ov.Elements()) == len(pv.Elements()) {
			oe := ov.Elements()
			for k, child := range pv.Elements() {
				if oc, ok := oe[k]; ok {
					compare(at.AtMapKey(k), child, oc, found)
					continue
				}
				*found = append(*found, mismatch{at.AtMapKey(k), child.String(), "nothing"})
			}
			return
		}
	case types.List:
		if ov, ok := o.(types.List); ok && !ov.IsNull() && len(ov.Elements()) == len(pv.Elements()) {
			oe := ov.Elements()
			for i, child := range pv.Elements() {
				compare(at.AtListIndex(i), child, oe[i], found)
			}
			return
		}
	case types.Set:
		if !fullyKnown(pv) {
			return
		}
	}
	if !p.Equal(o) {
		*found = append(*found, mismatch{at, p.String(), o.String()})
	}
}

// fullyKnown reports whether a value holds nothing unknown.
func fullyKnown(v attr.Value) bool {
	if v.IsUnknown() {
		return false
	}
	switch t := v.(type) {
	case types.Object:
		for _, a := range t.Attributes() {
			if !fullyKnown(a) {
				return false
			}
		}
	case types.Set:
		for _, e := range t.Elements() {
			if !fullyKnown(e) {
				return false
			}
		}
	case types.List:
		for _, e := range t.Elements() {
			if !fullyKnown(e) {
				return false
			}
		}
	case types.Map:
		for _, e := range t.Elements() {
			if !fullyKnown(e) {
				return false
			}
		}
	}
	return true
}

// secretText checks a secret as the router's pages check a passphrase:
// minLen to maxLen printable ASCII characters. Unlike stringvalidator's
// RegexMatches and LengthBetween, its errors give neither the value nor its
// length, since an error reaches the terminal and the run's logs.
func secretText(minLen, maxLen int) validator.String {
	return secretTextValidator{minLen, maxLen}
}

type secretTextValidator struct{ minLen, maxLen int }

func (v secretTextValidator) Description(context.Context) string {
	return fmt.Sprintf("%d to %d printable ASCII characters", v.minLen, v.maxLen)
}

func (v secretTextValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v secretTextValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	s := req.ConfigValue.ValueString()
	ok := len(s) >= v.minLen && len(s) <= v.maxLen
	for i := 0; ok && i < len(s); i++ {
		ok = s[i] >= 0x20 && s[i] <= 0x7e
	}
	if !ok {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid secret",
			"The value must be "+v.Description(ctx)+". (The value isn't shown, as it is secret.)")
	}
}
