// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Routing page (Network Settings > Routing, chunk 6224) edits
// cgi_routing.js:
//
//   - IPv4 static routes, in slots n 0 to 19: route_ipv4_idxen<n> ("1" for a
//     route), route_ipv4_ipaddr<n>, route_ipv4_mask<n> (the prefix length),
//     route_ipv4_gw<n>, route_ipv4_ifname<n> (always "lan0") and
//     route_ipv4_metric<n>. The routes are the slots from 0 up to the first
//     whose idxen isn't "1". Add writes the slot after the last route and
//     saves with action ui_routing and action_params
//     <destination>,<netmask>,<gateway>,<metric>; remove shifts every later
//     slot down one, sets the slot after the old last route to the remove's
//     defaults, and saves with action ui_del_route and no params. Each waits
//     5 s (ApplyRoute and RemoveRoute, spec 13.2). The page's edit rewrites a
//     route's slot and sends only the new route's params; how the router
//     replaces the old kernel route then is unknown, so this resource removes
//     a changed route and adds it anew, as two saves the page makes too.
//   - IPv6 static routes, db.cgi's table routes6, which the page reads from
//     the ROD routes6_Table, a string it evals into rows of [id, prefix,
//     gateway, metric, active]. It sends one request per change, each a
//     single object with string values: create {prefix6, gw6, metric6},
//     update the same with the row's id, delete {id}, each waiting 5 s
//     (spec 13.3).
//   - IGMP: route_igmp_filter, the "|"-joined interfaces whose box is
//     unticked, saved with action ui_igmp_filter, waiting 5 s (spec 13.4).
const routingPage = "routing"

const routeIPv4Slots = 20 // ARC_DEF_ROUTE_STATIC_IP4_MAXNUM

// routeIPv4Fields are a route's keys, in the order rearrange_entry copies
// them.
var routeIPv4Fields = []string{
	"route_ipv4_idxen", "route_ipv4_ipaddr", "route_ipv4_mask", "route_ipv4_gw", "route_ipv4_ifname", "route_ipv4_metric",
}

// routeIPv4Removed are the values RemoveRoute writes to the slot after the
// old last route, by field.
var routeIPv4Removed = []string{"0", "0.0.0.0", "0", "0.0.0.0", "", "1"}

// igmpInterfaces are the IGMP boxes, by attribute value, to the interface
// each stands for, in the page's order.
var igmpInterfaces = []struct{ name, iface string }{
	{"ethernet", "ethlan"},
	{"moca", "mocalan"},
	{"wifi_2_4ghz", "wlan1"},
	{"wifi_5ghz", "wlan2"},
	{"wifi_6ghz", "wlan3"},
}

func igmpNames() []string {
	names := make([]string, len(igmpInterfaces))
	for i, g := range igmpInterfaces {
		names[i] = g.name
	}
	return names
}

var routeType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"destination": types.StringType,
	"gateway":     types.StringType,
	"metric":      types.Int64Type,
}}

type routingModel struct {
	ID             types.String `tfsdk:"id"`
	IPv4Routes     types.Set    `tfsdk:"ipv4_routes"`
	IPv6Routes     types.Set    `tfsdk:"ipv6_routes"`
	IGMPInterfaces types.Set    `tfsdk:"igmp_interfaces"`
}

type routeModel struct {
	Destination types.String `tfsdk:"destination"`
	Gateway     types.String `tfsdk:"gateway"`
	Metric      types.Int64  `tfsdk:"metric"`
}

// route is a static route of either family.
type route struct {
	destination, gateway string
	metric               int64
}

// ipv6Route is a row of routes6: its id and its route.
type ipv6Route struct {
	id string
	route
}

func parseMetric(page, what, s string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("cgi_%s.js: %s's metric isn't a number: %q", page, what, s)
	}
	return n, nil
}

// readIPv4Routes reads the IPv4 routes as the page lists them: slots from 0
// up to the first whose idxen isn't "1".
func readIPv4Routes(p pages) ([]slotRow[route], error) {
	var rows []slotRow[route]
	for n := range routeIPv4Slots {
		if p.value(routingPage, slotKey("route_ipv4_idxen", n)) != "1" {
			break
		}
		metric, err := parseMetric(routingPage, slotKey("route_ipv4_metric", n), p.value(routingPage, slotKey("route_ipv4_metric", n)))
		if err != nil {
			return nil, err
		}
		rows = append(rows, slotRow[route]{n, route{
			destination: p.value(routingPage, slotKey("route_ipv4_ipaddr", n)) + "/" + p.value(routingPage, slotKey("route_ipv4_mask", n)),
			gateway:     p.value(routingPage, slotKey("route_ipv4_gw", n)),
			metric:      metric,
		}})
	}
	return rows, nil
}

// readIPv6Routes reads routes6_Table; a page without it reads as no routes.
func readIPv6Routes(p pages) ([]ipv6Route, error) {
	table, err := jsTable(p, routingPage, "routes6_Table")
	if err != nil {
		return nil, err
	}
	out := make([]ipv6Route, 0, len(table))
	for _, row := range table {
		if len(row) < 4 {
			return nil, fmt.Errorf("cgi_routing.js: routes6_Table holds a row of %d values", len(row))
		}
		metric, err := parseMetric(routingPage, "the IPv6 route "+row[0], row[3])
		if err != nil {
			return nil, err
		}
		out = append(out, ipv6Route{id: row[0], route: route{destination: row[1], gateway: row[2], metric: metric}})
	}
	return out, nil
}

func routeSet(rs []route) types.Set {
	elems := []attr.Value{}
	for _, r := range uniqueValues(rs) {
		elems = append(elems, types.ObjectValueMust(routeType.AttrTypes, map[string]attr.Value{
			"destination": types.StringValue(r.destination),
			"gateway":     types.StringValue(r.gateway),
			"metric":      types.Int64Value(r.metric),
		}))
	}
	return types.SetValueMust(routeType, elems)
}

// plannedRoutes are a set's routes, sorted.
func plannedRoutes(s types.Set) ([]route, error) {
	var models []routeModel
	if diags := s.ElementsAs(context.Background(), &models, false); diags.HasError() {
		return nil, fmt.Errorf("reading the planned routes: %v", diags)
	}
	out := make([]route, 0, len(models))
	for _, m := range models {
		out = append(out, route{destination: m.Destination.ValueString(), gateway: m.Gateway.ValueString(), metric: m.Metric.ValueInt64()})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.destination != b.destination {
			return a.destination < b.destination
		}
		if a.gateway != b.gateway {
			return a.gateway < b.gateway
		}
		return a.metric < b.metric
	})
	return out, nil
}

// routeAttributes are a route's attributes, with family's checks.
func routeAttributes(v6 bool) map[string]schema.Attribute {
	dest := "The destination network as `address/length` (`route_ipv4_ipaddr<n>` and `route_ipv4_mask<n>`), an " +
		"IPv4 address and a length of 1 to 32. Host bits are kept as written, as the page doesn't check them."
	gw := "The gateway (`route_ipv4_gw<n>`): an IPv4 address other than `0.0.0.0`."
	metric := "The metric (`route_ipv4_metric<n>`): 0 to 255."
	destCheck := stringCheck{description: "an IPv4 network as address/length", check: func(s string) error {
		_, err := parsePrefix(s, false, 1, 32)
		return err
	}}
	gwCheck := stringCheck{description: "an IPv4 address other than 0.0.0.0", check: func(s string) error {
		a, err := parseIPv4(s)
		if err == nil && a.IsUnspecified() {
			return fmt.Errorf("%q: the page refuses 0.0.0.0", s)
		}
		return err
	}}
	if v6 {
		dest = "The destination prefix as `address/length` (`prefix6`), an IPv6 address in canonical form (RFC " +
			"5952) and a length of 16 to 128."
		gw = "The gateway (`gw6`): an IPv6 address in canonical form, such as a link-local one."
		metric = "The metric (`metric6`): 0 to 255."
		destCheck = stringCheck{description: "an IPv6 prefix as address/length", check: func(s string) error {
			_, err := parsePrefix(s, true, 16, 128)
			return err
		}}
		gwCheck = stringCheck{description: "a canonical IPv6 address", check: func(s string) error {
			return checkIPv6(s)
		}}
	}
	return map[string]schema.Attribute{
		"destination": schema.StringAttribute{MarkdownDescription: dest, Required: true, Validators: []validator.String{destCheck}},
		"gateway":     schema.StringAttribute{MarkdownDescription: gw, Required: true, Validators: []validator.String{gwCheck}},
		"metric": schema.Int64Attribute{
			MarkdownDescription: metric,
			Required:            true,
			Validators:          []validator.Int64{int64validator.Between(0, 255)},
		},
	}
}

// NewRoutingResource returns `cr1000_routing`.
func NewRoutingResource() resource.Resource {
	return &singleton[routingModel]{
		name:  "routing",
		what:  "the routing settings",
		pages: []string{routingPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's static routes and IGMP interfaces, as Network Settings > Routing sets them. " +
				"The router has one routing table: creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"ipv4_routes": schema.SetNestedAttribute{
					MarkdownDescription: "The IPv4 static routes, at most 20 (`route_ipv4_*<n>`), all through the LAN: " +
						"every one, so that a route the configuration doesn't name is removed, and `ipv4_routes = []` " +
						"keeps the router without any. A changed route is removed and added anew.",
					Required:     true,
					Validators:   []validator.Set{setvalidator.SizeAtMost(routeIPv4Slots)},
					NestedObject: schema.NestedAttributeObject{Attributes: routeAttributes(false)},
				},
				"ipv6_routes": schema.SetNestedAttribute{
					MarkdownDescription: "The IPv6 static routes (db.cgi's `routes6`): every one, so that a route the " +
						"configuration doesn't name is deleted, and `ipv6_routes = []` keeps the router without any. A " +
						"route the plan adds updates a route to the same destination that the plan drops, keeping its " +
						"row, as the page's edit does; other routes are created and deleted.",
					Required:     true,
					NestedObject: schema.NestedAttributeObject{Attributes: routeAttributes(true)},
				},
				"igmp_interfaces": storedStringSet("The interfaces IGMP is enabled on, the page's ticked boxes: "+
					quoted(igmpNames())+" (Ethernet, MoCA, and the 2.4, 5 and 6 GHz Wi-Fi). The router keeps the others, "+
					"the ones not ticked, in `route_igmp_filter`.",
					setvalidator.ValueStringsAre(stringvalidator.OneOf(igmpNames()...))),
			},
		},
		read: func(p pages, prior *routingModel) (*routingModel, error) {
			v4, err := readIPv4Routes(p)
			if err != nil {
				return nil, err
			}
			v6, err := readIPv6Routes(p)
			if err != nil {
				return nil, err
			}
			var r4, r6 []route
			for _, r := range v4 {
				r4 = append(r4, r.value)
			}
			for _, r := range v6 {
				r6 = append(r6, r.route)
			}
			igmp := types.SetNull(types.StringType)
			if p.has(routingPage, "route_igmp_filter") {
				off := map[string]bool{}
				for _, i := range strings.Split(p.value(routingPage, "route_igmp_filter"), "|") {
					off[i] = true
				}
				on := []string{}
				for _, g := range igmpInterfaces {
					if !off[g.iface] {
						on = append(on, g.name)
					}
				}
				igmp = stringSet(on)
			}
			return &routingModel{ID: keepID(prior.ID), IPv4Routes: routeSet(r4), IPv6Routes: routeSet(r6), IGMPInterfaces: igmp}, nil
		},
		writes: func(p pages, plan, _, _ *routingModel) ([]client.Write, error) {
			var out []client.Write
			if !plan.IPv4Routes.IsNull() && !plan.IPv4Routes.IsUnknown() {
				ws, err := ipv4RouteWrites(p, plan.IPv4Routes)
				if err != nil {
					return nil, err
				}
				out = append(out, ws...)
			}
			if !plan.IPv6Routes.IsNull() && !plan.IPv6Routes.IsUnknown() {
				ws, err := ipv6RouteWrites(p, plan.IPv6Routes)
				if err != nil {
					return nil, err
				}
				out = append(out, ws...)
			}
			if s := plan.IGMPInterfaces; !s.IsNull() && fullyKnown(s) {
				on := map[string]bool{}
				for _, n := range setStrings(s) {
					on[n] = true
				}
				var off []string
				for _, g := range igmpInterfaces {
					if !on[g.name] {
						off = append(off, g.iface)
					}
				}
				c := newChanges(p)
				c.set(routingPage, "route_igmp_filter", strings.Join(off, "|"))
				if !c.empty() {
					out = append(out, client.Write{Action: "ui_igmp_filter", Changes: c.list(), Wait: 5 * time.Second})
				}
			}
			return out, nil
		},
	}
}

// ipv4RouteWrites removes the routes the plan drops, from the last slot
// down, then adds the ones it adds after the last route, each a save of its
// own as the page sends it.
func ipv4RouteWrites(p pages, routes types.Set) ([]client.Write, error) {
	want, err := plannedRoutes(routes)
	if err != nil {
		return nil, err
	}
	rows, err := readIPv4Routes(p)
	if err != nil {
		return nil, err
	}
	removed, added := diffSlots(rows, want)
	sort.Slice(removed, func(i, j int) bool { return removed[i].slot > removed[j].slot })
	st := newSlotStore(p, routingPage)
	count := len(rows)
	var out []client.Write
	for _, r := range removed {
		for s := r.slot; s < count; s++ {
			for _, f := range routeIPv4Fields {
				st.set(slotKey(f, s), st.get(slotKey(f, s+1)))
			}
		}
		for i, f := range routeIPv4Fields {
			st.set(slotKey(f, count), routeIPv4Removed[i])
		}
		count--
		out = append(out, client.Write{Action: "ui_del_route", Changes: st.changes(), Wait: 5 * time.Second})
	}
	for _, r := range added {
		if count >= routeIPv4Slots {
			return nil, fmt.Errorf("the router holds at most %d IPv4 static routes", routeIPv4Slots)
		}
		i := strings.LastIndexByte(r.destination, '/')
		ip, bits := r.destination[:i], r.destination[i+1:]
		n, err := strconv.Atoi(bits)
		if err != nil {
			return nil, fmt.Errorf("the route to %s: %w", r.destination, err)
		}
		metric := strconv.FormatInt(r.metric, 10)
		for j, v := range []string{"1", ip, bits, r.gateway, "lan0", metric} {
			st.set(slotKey(routeIPv4Fields[j], count), v)
		}
		count++
		out = append(out, client.Write{
			Action:  "ui_routing",
			Params:  strings.Join([]string{ip, dottedMask(n), r.gateway, metric}, ","),
			Changes: st.changes(),
			Wait:    5 * time.Second,
		})
	}
	return out, nil
}

// routes6Request is a single-object request to routes6, its fields in the
// page's order.
type routes6Request struct {
	Type string      `json:"type"`
	To   string      `json:"to"`
	Body routes6Body `json:"body"`
}

type routes6Body struct {
	ID      string `json:"id,omitempty"`
	Prefix6 string `json:"prefix6,omitempty"`
	GW6     string `json:"gw6,omitempty"`
	Metric6 string `json:"metric6,omitempty"`
}

func routes6Write(op, id string, r *route) client.Write {
	body := routes6Body{ID: id}
	if r != nil {
		body.Prefix6, body.GW6, body.Metric6 = r.destination, r.gateway, strconv.FormatInt(r.metric, 10)
	}
	return client.Write{DB: routes6Request{Type: op, To: "routes6", Body: body}, Wait: 5 * time.Second}
}

// ipv6RouteWrites creates, updates and deletes rows of routes6. A planned
// route the router lacks updates a row the plan drops when that row is the
// first with its destination, keeping its id, as the page's edit does.
func ipv6RouteWrites(p pages, routes types.Set) ([]client.Write, error) {
	want, err := plannedRoutes(routes)
	if err != nil {
		return nil, err
	}
	have, err := readIPv6Routes(p)
	if err != nil {
		return nil, err
	}
	rows := make([]slotRow[route], len(have))
	for i, h := range have {
		rows[i] = slotRow[route]{i, h.route}
	}
	removed, added := diffSlots(rows, want)
	var creates, updates, deletes []client.Write
	used := map[int]bool{}
	for _, r := range added {
		paired := false
		for _, old := range removed {
			if !used[old.slot] && old.value.destination == r.destination {
				used[old.slot] = true
				updates = append(updates, routes6Write("update", have[old.slot].id, &r))
				paired = true
				break
			}
		}
		if !paired {
			creates = append(creates, routes6Write("create", "", &r))
		}
	}
	for _, old := range removed {
		if !used[old.slot] {
			deletes = append(deletes, routes6Write("delete", have[old.slot].id, nil))
		}
	}
	return append(append(creates, updates...), deletes...), nil
}
