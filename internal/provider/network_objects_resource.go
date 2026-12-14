// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Network Objects (Network Settings > Network Objects, chunks 4683 and 7779)
// lists cgi_network_object.js's ROD netobjs.networkobjs, each {id, name,
// items: [{id, type, field1, field2, field3}]}, and saves through db.cgi's
// table netobj (saveButton, 7779@39007): a create {name, items} per new
// object, an update {id, name, items} per changed one, in which a kept item
// carries its id and fields, a new item has no id and a removed item is
// {id} alone, and one delete of multi_netobj, a list of {id}. The page lists
// only named objects (reload_networkObject, 7779@25431): the unnamed ones
// Access Control makes for a single device are never this resource's.
//
// Item types and their fields, as the page writes them (7779@28500):
//
//	1 IP Address   field1 the address, field2 "", field3 ""
//	2 IP Subnet    field1 the address, field2 the prefix length as a number, field3 ""
//	3 IP Range     field1 the first address, field2 the last
//	4 MAC Address  field1 "0", field2 the MAC in upper case, field3 "FF:FF:FF:FF:FF:FF"
//	5 Host Name    field1 the name, field2 "", field3 ""
//	6 DHCP Option  field1 "1" Vendor Class ID, "2" Client ID or "3" User Class ID; field2 the value; field3 ""
//
// Names are unique (validObjectandItem, 7779@43167), every object keeps at
// least one item, and an object an access control rule uses can't be
// removed (removeObject, 7779@37976).
const networkObjectPage = "network_object"

// netobjDHCPOptions are the DHCP Option item's kinds.
var netobjDHCPOptions = map[string]string{"vendor_class_id": "1", "client_id": "2", "user_class_id": "3"}

// netobjSubnetPattern is an address and a prefix length of 1 to 32: the page
// refuses the mask 0.0.0.0.
var netobjSubnetPattern = regexp.MustCompile(`^` + fwIPv4Core + `/([1-9]|[12][0-9]|3[0-2])$`)

// netobjHostname is the interface's validHostname (app.js@45283).
var netobjHostname = regexp.MustCompile(`^[a-zA-Z0-9]$|^[a-zA-Z0-9][a-zA-Z0-9\-_.]*[a-zA-Z0-9]$`)

func netobjHostnameProblem(s string) string {
	if !netobjHostname.MatchString(s) {
		return "a host name has only letters, digits, -, _ and ., and starts and ends with a letter or digit"
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" || len(label) > 63 {
			return "each label of a host name, between dots, is 1 to 63 characters"
		}
	}
	for _, bad := range []string{"--", "-.", ".-", "_-", "__", "_.", "._"} {
		if strings.Contains(s, bad) {
			return "a host name doesn't contain " + bad
		}
	}
	return ""
}

var netobjRangeType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"from": types.StringType,
	"to":   types.StringType,
}}

var netobjDHCPOptionType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"option": types.StringType,
	"value":  types.StringType,
}}

var netobjItemType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"ip_address":  types.StringType,
	"ip_subnet":   types.StringType,
	"ip_range":    netobjRangeType,
	"mac_address": types.StringType,
	"host_name":   types.StringType,
	"dhcp_option": netobjDHCPOptionType,
}}

var netobjObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"items": types.SetType{ElemType: netobjItemType},
}}

// netobjItemKinds are an item's attributes, of which it sets exactly one.
var netobjItemKinds = []string{"ip_address", "ip_subnet", "ip_range", "mac_address", "host_name", "dhcp_option"}

type networkObjectsModel struct {
	ID      types.String `tfsdk:"id"`
	Objects types.Map    `tfsdk:"objects"`
}

// netobjRow is a network object as the router lists it.
type netobjRow struct {
	ID    fwText          `json:"id"`
	Name  string          `json:"name"`
	Items []netobjRowItem `json:"items"`
}

type netobjRowItem struct {
	ID     fwText `json:"id"`
	Type   fwText `json:"type"`
	Field1 fwText `json:"field1"`
	Field2 fwText `json:"field2"`
	Field3 fwText `json:"field3"`
}

// netobjItem is an item as this resource compares and writes it.
type netobjItem struct {
	Type                   int
	Field1, Field2, Field3 string
}

// key is what makes two items the same: the fields that mean something for
// the item's type, so that the placeholders the router or the Access Control
// page leave in the others don't matter.
func (it netobjItem) key() string {
	switch it.Type {
	case 4:
		return "4|" + it.Field2
	case 1, 5:
		return strconv.Itoa(it.Type) + "|" + it.Field1
	default:
		return strconv.Itoa(it.Type) + "|" + it.Field1 + "|" + it.Field2
	}
}

// body is the item as the page sends it, with id when kept.
func (it netobjItem) body(id fwText) map[string]any {
	b := map[string]any{"type": it.Type, "field1": it.Field1, "field2": it.Field2, "field3": it.Field3}
	if it.Type == 2 {
		if n, err := strconv.Atoi(it.Field2); err == nil {
			b["field2"] = n // netmaskToCIDR's number
		}
	}
	if id != "" {
		b["id"] = fwID(id)
	}
	return b
}

// netobjFromRow reads a router item.
func netobjFromRow(ri netobjRowItem) (netobjItem, error) {
	t, err := strconv.Atoi(string(ri.Type))
	if err != nil || t < 1 || t > 6 {
		return netobjItem{}, fmt.Errorf("an item of type %q, which this provider doesn't know", ri.Type)
	}
	it := netobjItem{Type: t, Field1: string(ri.Field1), Field2: string(ri.Field2), Field3: string(ri.Field3)}
	switch t {
	case 1, 5:
		it.Field2, it.Field3 = "", ""
	case 2, 3, 6:
		it.Field3 = ""
	case 4:
		it.Field1, it.Field3 = "0", "FF:FF:FF:FF:FF:FF"
	}
	return it, nil
}

// value is the item as the resource's attribute holds it.
func (it netobjItem) value() attr.Value {
	attrs := map[string]attr.Value{
		"ip_address":  types.StringNull(),
		"ip_subnet":   types.StringNull(),
		"ip_range":    types.ObjectNull(netobjRangeType.AttrTypes),
		"mac_address": types.StringNull(),
		"host_name":   types.StringNull(),
		"dhcp_option": types.ObjectNull(netobjDHCPOptionType.AttrTypes),
	}
	switch it.Type {
	case 1:
		attrs["ip_address"] = types.StringValue(it.Field1)
	case 2:
		attrs["ip_subnet"] = types.StringValue(it.Field1 + "/" + it.Field2)
	case 3:
		attrs["ip_range"] = types.ObjectValueMust(netobjRangeType.AttrTypes, map[string]attr.Value{
			"from": types.StringValue(it.Field1), "to": types.StringValue(it.Field2),
		})
	case 4:
		attrs["mac_address"] = types.StringValue(it.Field2)
	case 5:
		attrs["host_name"] = types.StringValue(it.Field1)
	case 6:
		option := it.Field1
		for name, stored := range netobjDHCPOptions {
			if stored == it.Field1 {
				option = name
			}
		}
		attrs["dhcp_option"] = types.ObjectValueMust(netobjDHCPOptionType.AttrTypes, map[string]attr.Value{
			"option": types.StringValue(option), "value": types.StringValue(it.Field2),
		})
	}
	return types.ObjectValueMust(netobjItemType.AttrTypes, attrs)
}

// netobjFromValue reads a planned item.
func netobjFromValue(v attr.Value) (netobjItem, error) {
	obj, ok := v.(types.Object)
	if !ok || !fullyKnown(obj) {
		return netobjItem{}, errors.New("an item isn't known")
	}
	a := obj.Attributes()
	str := func(name string) (string, bool) {
		s, ok := a[name].(types.String)
		if !ok || s.IsNull() {
			return "", false
		}
		return s.ValueString(), true
	}
	sub := func(name, field string) (string, bool) {
		o, ok := a[name].(types.Object)
		if !ok || o.IsNull() {
			return "", false
		}
		s, _ := o.Attributes()[field].(types.String)
		return s.ValueString(), true
	}
	if s, ok := str("ip_address"); ok {
		return netobjItem{Type: 1, Field1: s}, nil
	}
	if s, ok := str("ip_subnet"); ok {
		addr, prefix, _ := strings.Cut(s, "/")
		return netobjItem{Type: 2, Field1: addr, Field2: prefix}, nil
	}
	if from, ok := sub("ip_range", "from"); ok {
		to, _ := sub("ip_range", "to")
		return netobjItem{Type: 3, Field1: from, Field2: to}, nil
	}
	if s, ok := str("mac_address"); ok {
		return netobjItem{Type: 4, Field1: "0", Field2: s, Field3: "FF:FF:FF:FF:FF:FF"}, nil
	}
	if s, ok := str("host_name"); ok {
		return netobjItem{Type: 5, Field1: s}, nil
	}
	if option, ok := sub("dhcp_option", "option"); ok {
		value, _ := sub("dhcp_option", "value")
		if stored, ok := netobjDHCPOptions[option]; ok {
			option = stored
		}
		return netobjItem{Type: 6, Field1: option, Field2: value}, nil
	}
	return netobjItem{}, errors.New("an item sets none of " + strings.Join(netobjItemKinds, ", "))
}

// netobjRows reads the network objects page lists, all of them.
func netobjRows(p pages, page string) ([]netobjRow, error) {
	var table struct {
		Objects []netobjRow `json:"networkobjs"`
	}
	if err := p.rod(page, "netobjs", &table); err != nil {
		return nil, err
	}
	return table.Objects, nil
}

// netobjNamed reads the named network objects, by name.
func netobjNamed(p pages, page string) (map[string]netobjRow, error) {
	rows, err := netobjRows(p, page)
	if err != nil {
		return nil, err
	}
	named := map[string]netobjRow{}
	for _, r := range rows {
		if r.Name == "" {
			continue
		}
		if _, dup := named[r.Name]; dup {
			return nil, fmt.Errorf("the router has two network objects named %q", r.Name)
		}
		named[r.Name] = r
	}
	return named, nil
}

// NewNetworkObjectsResource returns `cr1000_network_objects`.
func NewNetworkObjectsResource() resource.Resource {
	return &singleton[networkObjectsModel]{
		name:  "network_objects",
		what:  "the network objects",
		pages: []string{networkObjectPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's named network objects, as Network Settings > Network Objects lists " +
				"them: every one, so that an object the configuration doesn't name is deleted, and `objects = {}` " +
				"keeps the router without any. Access control rules name an object to block (`cr1000_access_controls`). " +
				"The unnamed objects Access Control makes for a single device are not this resource's, and it never " +
				"touches them. An object a rule uses can't be deleted: remove the rule first. The router has one " +
				"table: creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"objects": schema.MapNestedAttribute{
					MarkdownDescription: "The objects, by name, which is unique, as the page requires.",
					Required:            true,
					Validators:          []validator.Map{mapvalidator.KeysAre(stringvalidator.LengthAtLeast(1))},
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"items": schema.SetNestedAttribute{
							MarkdownDescription: "The object's items, at least one. Each sets exactly one of " +
								quoted(netobjItemKinds) + ".",
							Required:   true,
							Validators: []validator.Set{setvalidator.SizeAtLeast(1)},
							NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
								"ip_address": schema.StringAttribute{
									MarkdownDescription: "An IP Address item (type 1): an IPv4 address (`field1`).",
									Optional:            true,
									Validators:          []validator.String{fwIPv4Validator()},
								},
								"ip_subnet": schema.StringAttribute{
									MarkdownDescription: "An IP Subnet item (type 2): an IPv4 address and a prefix length " +
										"of 1 to 32, as `10.0.0.0/24` (`field1` and `field2`).",
									Optional: true,
									Validators: []validator.String{stringvalidator.RegexMatches(netobjSubnetPattern,
										"must be an IPv4 address and a prefix length of 1 to 32, as 10.0.0.0/24")},
								},
								"ip_range": schema.SingleNestedAttribute{
									MarkdownDescription: "An IP Range item (type 3): the first and last IPv4 addresses " +
										"(`field1` and `field2`).",
									Optional: true,
									Attributes: map[string]schema.Attribute{
										"from": schema.StringAttribute{
											MarkdownDescription: "The first address.",
											Required:            true,
											Validators:          []validator.String{fwIPv4Validator()},
										},
										"to": schema.StringAttribute{
											MarkdownDescription: "The last address, not before `from`.",
											Required:            true,
											Validators:          []validator.String{fwIPv4Validator()},
										},
									},
								},
								"mac_address": schema.StringAttribute{
									MarkdownDescription: "A MAC Address item (type 4): a MAC address in upper case, as the " +
										"page writes it (`field2`).",
									Optional: true,
									Validators: []validator.String{stringvalidator.RegexMatches(fwMACUpper,
										"must be a MAC address in upper case, as AA:BB:CC:DD:EE:FF")},
								},
								"host_name": schema.StringAttribute{
									MarkdownDescription: "A Host Name item (type 5): a host name (`field1`).",
									Optional:            true,
									Validators: []validator.String{fwFunc{
										desc:  "must be a host name",
										check: netobjHostnameProblem,
									}},
								},
								"dhcp_option": schema.SingleNestedAttribute{
									MarkdownDescription: "A DHCP Option item (type 6): a value a client sends in a DHCP " +
										"option (`field1` and `field2`).",
									Optional: true,
									Attributes: map[string]schema.Attribute{
										"option": schema.StringAttribute{
											MarkdownDescription: "The option: " + quoted(enumNames(netobjDHCPOptions)) + ".",
											Required:            true,
											Validators:          []validator.String{stringvalidator.OneOf(enumNames(netobjDHCPOptions)...)},
										},
										"value": schema.StringAttribute{
											MarkdownDescription: "The value.",
											Required:            true,
											Validators:          []validator.String{stringvalidator.LengthAtLeast(1)},
										},
									},
								},
							}},
						},
					}},
				},
			},
		},
		validate: func(config *networkObjectsModel, diags *diag.Diagnostics) {
			if !fwKnown(config.Objects) {
				return
			}
			for name, ov := range config.Objects.Elements() {
				obj, ok := ov.(types.Object)
				if !ok || !fwKnown(obj) {
					continue
				}
				items, ok := obj.Attributes()["items"].(types.Set)
				if !ok || !fwKnown(items) {
					continue
				}
				for _, iv := range items.Elements() {
					netobjValidateItem(iv, path.Root("objects").AtMapKey(name).AtName("items").AtSetValue(iv), diags)
				}
			}
		},
		read: func(p pages, prior *networkObjectsModel) (*networkObjectsModel, error) {
			named, err := netobjNamed(p, networkObjectPage)
			if err != nil {
				return nil, err
			}
			objects := map[string]attr.Value{}
			for name, row := range named {
				seen := map[string]bool{}
				var items []attr.Value
				for _, ri := range row.Items {
					it, err := netobjFromRow(ri)
					if err != nil {
						return nil, fmt.Errorf("network object %q holds %w", name, err)
					}
					if !seen[it.key()] {
						seen[it.key()] = true
						items = append(items, it.value())
					}
				}
				objects[name] = types.ObjectValueMust(netobjObjectType.AttrTypes, map[string]attr.Value{
					"items": types.SetValueMust(netobjItemType, items),
				})
			}
			return &networkObjectsModel{ID: keepID(prior.ID), Objects: types.MapValueMust(netobjObjectType, objects)}, nil
		},
		writes: func(p pages, plan, _, _ *networkObjectsModel) ([]client.Write, error) {
			named, err := netobjNamed(p, networkObjectPage)
			if err != nil {
				return nil, err
			}
			want, err := netobjPlanned(plan.Objects)
			if err != nil {
				return nil, err
			}
			var ws []client.Write
			for _, name := range sortedNames(want) {
				if _, ok := named[name]; ok {
					continue
				}
				var items []map[string]any
				for _, it := range want[name] {
					items = append(items, it.body(""))
				}
				ws = append(ws, client.Write{DB: dbRequest("create", "netobj", map[string]any{"name": name, "items": items})})
			}
			for _, name := range sortedNames(want) {
				row, ok := named[name]
				if !ok {
					continue
				}
				items, changed, err := netobjUpdateItems(row, want[name])
				if err != nil {
					return nil, fmt.Errorf("network object %q holds %w", name, err)
				}
				if changed {
					ws = append(ws, client.Write{DB: dbRequest("update", "netobj",
						map[string]any{"id": fwID(row.ID), "name": name, "items": items})})
				}
			}
			var deletes []map[string]any
			var gone []string
			for _, name := range sortedNames(named) {
				if _, ok := want[name]; !ok {
					deletes = append(deletes, map[string]any{"id": fwID(named[name].ID)})
					gone = append(gone, name)
				}
			}
			if len(deletes) > 0 {
				if err := netobjCheckUnused(p, named, gone); err != nil {
					return nil, err
				}
				// The page sends this delete at every save, even empty; this
				// resource sends it only with something to delete, so that a
				// plan without changes writes nothing.
				ws = append(ws, client.Write{DB: dbRequest("delete", "multi_netobj", deletes)})
			}
			return ws, nil
		},
	}
}

// netobjValidateItem checks that an item sets exactly one kind, and a range's
// order.
func netobjValidateItem(v attr.Value, at path.Path, diags *diag.Diagnostics) {
	obj, ok := v.(types.Object)
	if !ok || !fwKnown(obj) {
		return
	}
	var set []string
	for _, kind := range netobjItemKinds {
		a := obj.Attributes()[kind]
		if a.IsUnknown() {
			return // Left for the plan.
		}
		if !a.IsNull() {
			set = append(set, kind)
		}
	}
	if len(set) != 1 {
		diags.AddAttributeError(at, "An item sets exactly one kind",
			fmt.Sprintf("Each item sets exactly one of %s; this one sets %d.", strings.Join(netobjItemKinds, ", "), len(set)))
		return
	}
	if r, ok := obj.Attributes()["ip_range"].(types.Object); ok && fwKnown(r) {
		from, _ := r.Attributes()["from"].(types.String)
		to, _ := r.Attributes()["to"].(types.String)
		if !fwKnown(from) || !fwKnown(to) {
			return
		}
		a, okA := fwParseIPv4(from.ValueString())
		b, okB := fwParseIPv4(to.ValueString())
		if okA && okB && b.Less(a) {
			diags.AddAttributeError(at.AtName("ip_range"), "A range ends before it starts",
				"The range's to address is before its from address, which the page refuses.")
		}
	}
}

// netobjPlanned reads the planned objects' items, each list sorted by key.
func netobjPlanned(objects types.Map) (map[string][]netobjItem, error) {
	out := map[string][]netobjItem{}
	for name, ov := range objects.Elements() {
		obj, ok := ov.(types.Object)
		if !ok {
			return nil, fmt.Errorf("network object %q isn't known", name)
		}
		items, ok := obj.Attributes()["items"].(types.Set)
		if !ok {
			return nil, fmt.Errorf("network object %q's items aren't known", name)
		}
		var list []netobjItem
		for _, iv := range items.Elements() {
			it, err := netobjFromValue(iv)
			if err != nil {
				return nil, fmt.Errorf("network object %q: %w", name, err)
			}
			list = append(list, it)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].key() < list[j].key() })
		out[name] = list
	}
	return out, nil
}

// netobjUpdateItems are the items of an update that turns row's items into
// want, as the page sends them: the router's items in its order, each kept
// with its id and fields or removed as {id} alone, then the new ones without
// an id. changed is false when row already has exactly want.
func netobjUpdateItems(row netobjRow, want []netobjItem) ([]map[string]any, bool, error) {
	wanted := map[string]bool{}
	for _, it := range want {
		wanted[it.key()] = true
	}
	kept := map[string]bool{}
	changed := false
	var items []map[string]any
	for _, ri := range row.Items {
		it, err := netobjFromRow(ri)
		if err != nil {
			return nil, false, err
		}
		if wanted[it.key()] && !kept[it.key()] {
			kept[it.key()] = true
			items = append(items, it.body(ri.ID))
			continue
		}
		changed = true
		items = append(items, map[string]any{"id": fwID(ri.ID)})
	}
	for _, it := range want {
		if !kept[it.key()] {
			changed = true
			items = append(items, it.body(""))
		}
	}
	return items, changed, nil
}

// netobjCheckUnused refuses to delete an object a rule uses, as the page's
// removeObject does.
func netobjCheckUnused(p pages, named map[string]netobjRow, gone []string) error {
	if pg, ok := p[networkObjectPage]; !ok || pg.ROD["accesscontrols"] == nil {
		return nil // The page lists no rules to check.
	}
	rules, err := aclRows(p, networkObjectPage)
	if err != nil {
		return err
	}
	for _, name := range gone {
		id := string(named[name].ID)
		for _, r := range rules {
			for _, used := range strings.Split(string(r.NetobjID), ",") {
				if strings.TrimSpace(used) == id {
					return fmt.Errorf("network object %q is in use by access control rule %s: remove the rule "+
						"(`cr1000_access_controls`) before the object", name, r.ID)
				}
			}
		}
	}
	return nil
}
