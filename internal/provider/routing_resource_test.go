// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// routingRouter is a router whose cgi_routing.js is shaped as the CR1000B's:
// two IPv4 routes, then two slots holding the remove's defaults, then empty
// slots; three IPv6 routes through link-local gateways, in routes6_Table as
// the JavaScript literal the page evals; and IGMP on everywhere.
func routingRouter() *fakerouter.Router {
	r := fakerouter.New()
	for n := range routeIPv4Slots {
		for _, f := range routeIPv4Fields {
			r.Set(routingPage, slotKey(f, n), "")
		}
	}
	for n, vals := range [][]string{
		{"1", "100.64.0.0", "10", "10.23.2.171", "lan0", "1"},
		{"1", "10.131.80.0", "24", "10.23.2.171", "lan0", "1"},
		routeIPv4Removed,
		routeIPv4Removed,
	} {
		for i, f := range routeIPv4Fields {
			r.Set(routingPage, slotKey(f, n), vals[i])
		}
	}
	r.Set(routingPage, "route_igmp_filter", "")
	r.Set(routingPage, "net_name", "Network (Home/Office)")
	r.Set(routingPage, "wan6_proto", "dhcpv6")
	r.HandleTable("routes6", "id", false)
	defer r.Lock()()
	r.Tables["routes6"] = []map[string]any{
		{"id": 3, "prefix6": "fd00:a::/48", "gw6": "fe80::1", "metric6": "1"},
		{"id": 4, "prefix6": "fd00:b::/64", "gw6": "fe80::2", "metric6": "1"},
		{"id": 5, "prefix6": "2001:db8:1::/64", "gw6": "fe80::1", "metric6": "1"},
	}
	r.ROD[routingPage] = map[string]any{
		"routes6_Table": func() any {
			var b strings.Builder
			b.WriteString("[")
			for _, row := range r.Tables["routes6"] {
				fmt.Fprintf(&b, "['%v','%v','%v','%v','1'],", row["id"], row["prefix6"], row["gw6"], row["metric6"])
			}
			b.WriteString("]")
			return b.String()
		},
		"rTable":            "[ '0.0.0.0','0.0.0.0','192.0.2.1','0','WAN']",
		"ipv6_active_rules": "[]",
	}
	return r
}

const routingAdopted = `resource "cr1000_routing" "this" {
  ipv4_routes = [
    { destination = "100.64.0.0/10", gateway = "10.23.2.171", metric = 1 },
    { destination = "10.131.80.0/24", gateway = "10.23.2.171", metric = 1 },
  ]
  ipv6_routes = [
    { destination = "fd00:a::/48", gateway = "fe80::1", metric = 1 },
    { destination = "fd00:b::/64", gateway = "fe80::2", metric = 1 },
    { destination = "2001:db8:1::/64", gateway = "fe80::1", metric = 1 },
  ]
}`

func TestRoutingResource(t *testing.T) {
	r := routingRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// The router's routes, written out, write nothing.
				Config: fakeConfig + routingAdopted,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_routing.this", "ipv4_routes.#", "2"),
					resource.TestCheckResourceAttr("cr1000_routing.this", "ipv6_routes.#", "3"),
					resource.TestCheckResourceAttr("cr1000_routing.this", "igmp_interfaces.#", "5"),
					func(*tfstate.State) error {
						defer r.Lock()()
						if len(r.Forms) != 0 || len(r.DB) != 0 {
							t.Errorf("adopting sent %d forms and %d db.cgi requests", len(r.Forms), len(r.DB))
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_routing.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// An IPv4 route goes as the page removes one, shifting the
				// slots after it down; another is added after the last. IPv6
				// rows are created, updated in place and deleted.
				Config: fakeConfig + `resource "cr1000_routing" "this" {
  ipv4_routes = [
    { destination = "10.131.80.0/24", gateway = "10.23.2.171", metric = 1 },
    { destination = "192.168.50.0/24", gateway = "10.23.2.5", metric = 2 },
  ]
  ipv6_routes = [
    { destination = "fd00:a::/48", gateway = "fe80::1", metric = 5 },
    { destination = "fd00:b::/64", gateway = "fe80::2", metric = 1 },
    { destination = "fd00:c::/64", gateway = "fe80::3", metric = 1 },
  ]
  igmp_interfaces = ["ethernet", "wifi_2_4ghz", "wifi_5ghz"]
}`,
				Check: func(*tfstate.State) error {
					fs := lastForms(t, r, 3)
					checkForm(t, fs[0], "ui_del_route", "", map[string]string{
						"route_ipv4_ipaddr0": "10.131.80.0", "route_ipv4_mask0": "24",
						"route_ipv4_idxen1": "0", "route_ipv4_ipaddr1": "0.0.0.0", "route_ipv4_mask1": "0",
						"route_ipv4_gw1": "0.0.0.0", "route_ipv4_ifname1": "",
					})
					checkForm(t, fs[1], "ui_routing", "192.168.50.0,255.255.255.0,10.23.2.5,2", map[string]string{
						"route_ipv4_idxen1": "1", "route_ipv4_ipaddr1": "192.168.50.0", "route_ipv4_mask1": "24",
						"route_ipv4_gw1": "10.23.2.5", "route_ipv4_ifname1": "lan0", "route_ipv4_metric1": "2",
					})
					checkForm(t, fs[2], "ui_igmp_filter", "", map[string]string{"route_igmp_filter": "mocalan|wlan3"})
					defer r.Lock()()
					want := []map[string]any{
						{"type": "create", "to": "routes6", "body": map[string]any{"prefix6": "fd00:c::/64", "gw6": "fe80::3", "metric6": "1"}},
						{"type": "update", "to": "routes6", "body": map[string]any{"id": "3", "prefix6": "fd00:a::/48", "gw6": "fe80::1", "metric6": "5"}},
						{"type": "delete", "to": "routes6", "body": map[string]any{"id": "5"}},
					}
					got := make([]map[string]any, len(r.DB))
					for i, req := range r.DB {
						got[i] = map[string]any{}
						for k, v := range req {
							got[i][k] = v
						}
						if body, ok := req["body"].(map[string]any); ok && req["type"] == "create" {
							// The fake router gives the row it creates an id in
							// the request it recorded.
							b := map[string]any{}
							for k, v := range body {
								if k != "id" {
									b[k] = v
								}
							}
							got[i]["body"] = b
						}
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("db.cgi took %v; want %v", got, want)
					}
					return nil
				},
			},
			{
				// No routes, and IGMP everywhere.
				Config: fakeConfig + `resource "cr1000_routing" "this" {
  ipv4_routes     = []
  ipv6_routes     = []
  igmp_interfaces = ["ethernet", "moca", "wifi_2_4ghz", "wifi_5ghz", "wifi_6ghz"]
}`,
				Check: func(*tfstate.State) error {
					fs := lastForms(t, r, 3)
					checkForm(t, fs[0], "ui_del_route", "", map[string]string{
						"route_ipv4_idxen1": "0", "route_ipv4_ipaddr1": "0.0.0.0", "route_ipv4_mask1": "0",
						"route_ipv4_gw1": "0.0.0.0", "route_ipv4_ifname1": "", "route_ipv4_metric1": "1",
					})
					checkForm(t, fs[1], "ui_del_route", "", map[string]string{
						"route_ipv4_idxen0": "0", "route_ipv4_ipaddr0": "0.0.0.0", "route_ipv4_mask0": "0",
						"route_ipv4_gw0": "0.0.0.0", "route_ipv4_ifname0": "",
					})
					checkForm(t, fs[2], "ui_igmp_filter", "", map[string]string{"route_igmp_filter": ""})
					defer r.Lock()()
					if n := len(r.Tables["routes6"]); n != 0 {
						t.Errorf("%d IPv6 routes remain", n)
					}
					return nil
				},
			},
		},
	})
}

// routes6_Table reads whether the page writes it as a string of the literal,
// as a JavaScript literal itself, or as JSON.
func TestReadIPv6Routes(t *testing.T) {
	want := []ipv6Route{{id: "3", route: route{destination: "fd00:a::/48", gateway: "fe80::1", metric: 1}}}
	for _, script := range []string{
		`addROD("routes6_Table", "[['3','fd00:a::/48','fe80::1','1','1']]");`,
		`addROD("routes6_Table", [['3','fd00:a::/48','fe80::1','1','1'],]);`,
		`addROD("routes6_Table", [["3","fd00:a::/48","fe80::1","1","1"]]);`,
	} {
		page, err := client.ParsePage([]byte(`addCfg("route_igmp_filter", "x", "");` + script))
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		got, err := readIPv6Routes(pages{routingPage: page})
		if err != nil {
			t.Errorf("%s: %v", script, err)
		} else if !reflect.DeepEqual(got, want) {
			t.Errorf("%s read as %v", script, got)
		}
	}
}

// The router writes routes6_Table as a JavaScript literal, single-quoted,
// sometimes with a comma before a closing bracket.
func TestParseJSArray(t *testing.T) {
	for src, want := range map[string]any{
		`[['3','fd00:a::/48','fe80::1','1','1'],['4','fd00:b::/64','fe80::2','1','0']]`: []any{
			[]any{"3", "fd00:a::/48", "fe80::1", "1", "1"},
			[]any{"4", "fd00:b::/64", "fe80::2", "1", "0"},
		},
		`[['fd00:a::/48','fe80::1','1'],]`: []any{[]any{"fd00:a::/48", "fe80::1", "1"}},
		`[ ]`:                              []any{},
		`[ 1, "a\"b", 'c\'d' ]`:            []any{"1", `a"b`, "c'd"},
	} {
		got, err := parseJSArray(src)
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s read as %v", src, got)
		}
	}
	for _, src := range []string{`[`, `['a'`, `'a'`, `[1 2]`, `[] x`} {
		if _, err := parseJSArray(src); err == nil {
			t.Errorf("%s read without an error", src)
		}
	}
}
