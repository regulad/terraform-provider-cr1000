// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// aclRouter serves a named network object Kids (3), an unnamed one for
// 10.23.0.9 (5), a schedule rule Bedtime (7), and two rules: one blocking
// everything (20), and one blocking the unnamed object's device from HTTP
// and HTTPS at bedtime (21).
func aclRouter() *fakerouter.Router {
	r := fakerouter.New()
	fwTables(r)
	defer r.Lock()()
	r.Tables["netobj"] = []map[string]any{
		{"id": 3, "name": "Kids", "items": []any{map[string]any{"id": 4, "type": 1, "field1": "10.23.2.10", "field2": "", "field3": ""}}},
		{"id": 5, "name": "", "items": []any{map[string]any{"id": 6, "type": 1, "field1": "10.23.0.9"}}},
	}
	r.Tables["schedulerule"] = []map[string]any{
		{"id": 7, "name": "Bedtime", "type": "1", "schedules": []any{map[string]any{
			"day": "Sun", "times": []any{map[string]any{"start": "21:00", "end": "07:00"}},
		}}},
	}
	r.Tables["accesscontrol"] = []map[string]any{
		{"id": 20, "enable": 1, "netobj_id": "0", "port_rule_id": "0", "schedule_rule_id": 0},
		{"id": 21, "enable": 1, "netobj_id": "5", "port_rule_id": "2,3", "schedule_rule_id": "7"},
	}
	return r
}

// aclBodies returns the access control requests sent since the n-th.
func aclBodies(r *fakerouter.Router, from int) []map[string]any {
	defer r.Lock()()
	var out []map[string]any
	for _, req := range r.DB[from:] {
		if req["to"] == "accesscontrol" {
			out = append(out, req)
		}
	}
	return out
}

func TestAccessControlsResource(t *testing.T) {
	r := aclRouter()
	var sent int
	mark := func(*tfstate.State) error { sent = fwDBCount(r); return nil }
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting the router's rules, written out, writes nothing.
				Config: fakeConfig + `resource "cr1000_access_controls" "this" {
  rules = [
    {},
    { device_ip = "10.23.0.9", services = ["HTTP", "HTTPS"], schedule = "Bedtime" },
  ]
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_access_controls.this", "rules.#", "2"),
					func(*tfstate.State) error {
						if n := fwDBCount(r); n != 0 {
							t.Errorf("adopting sent %d requests", n)
						}
						return nil
					},
				),
			},
			{
				// A new rule for Kids is created; the rule for every device
				// changes in place, keeping its id.
				Config: fakeConfig + `resource "cr1000_access_controls" "this" {
  rules = [
    { services = ["Telnet"] },
    { device_ip = "10.23.0.9", services = ["HTTP", "HTTPS"], schedule = "Bedtime" },
    { network_object = "Kids", services = ["FTP", "HTTP", "Telnet"] },
  ]
}`,
				Check: resource.ComposeTestCheckFunc(
					func(*tfstate.State) error {
						reqs := aclBodies(r, 0)
						if len(reqs) != 2 {
							t.Fatalf("the change sent %v", reqs)
						}
						create, _ := reqs[0]["body"].(map[string]any)
						if reqs[0]["type"] != "create" || create["netobj_id"] != "3" || create["port_rule_id"] != "1,10,2" ||
							create["schedule_rule_id"] != float64(0) || create["new_devices"] != "" || create["enable"] != float64(1) {
							t.Errorf("the create sent %v", reqs[0])
						}
						update, _ := reqs[1]["body"].(map[string]any)
						if reqs[1]["type"] != "update" || fmt.Sprint(update["id"]) != "20" || update["netobj_id"] != "0" ||
							update["port_rule_id"] != "10" {
							t.Errorf("the update sent %v", reqs[1])
						}
						return nil
					},
					mark,
				),
			},
			{
				// The unnamed object's rule, always now: its object is kept by
				// id rather than made again.
				Config: fakeConfig + `resource "cr1000_access_controls" "this" {
  rules = [
    { services = ["Telnet"] },
    { device_ip = "10.23.0.9", services = ["HTTP", "HTTPS"] },
    { network_object = "Kids", services = ["FTP", "HTTP", "Telnet"] },
  ]
}`,
				Check: resource.ComposeTestCheckFunc(
					func(*tfstate.State) error {
						reqs := aclBodies(r, sent)
						if len(reqs) != 1 {
							t.Fatalf("the change sent %v", reqs)
						}
						body, _ := reqs[0]["body"].(map[string]any)
						if reqs[0]["type"] != "update" || fmt.Sprint(body["id"]) != "21" || body["netobj_id"] != "5" ||
							body["new_devices"] != "" || body["schedule_rule_id"] != float64(0) {
							t.Errorf("the update sent %v", reqs[0])
						}
						return nil
					},
					mark,
				),
			},
			{
				ResourceName:      "cr1000_access_controls.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// A new device is sent as new_devices, as the page's device
				// list sends it.
				Config: fakeConfig + `resource "cr1000_access_controls" "this" {
  rules = [
    { services = ["Telnet"] },
    { device_ip = "10.23.0.9", services = ["HTTP", "HTTPS"] },
    { network_object = "Kids", services = ["FTP", "HTTP", "Telnet"] },
    { device_ip = "10.23.0.12", schedule = "Bedtime" },
  ]
}`,
				Check: resource.ComposeTestCheckFunc(
					func(*tfstate.State) error {
						reqs := aclBodies(r, sent)
						if len(reqs) != 1 {
							t.Fatalf("the change sent %v", reqs)
						}
						body, _ := reqs[0]["body"].(map[string]any)
						if reqs[0]["type"] != "create" || body["netobj_id"] != "" || body["new_devices"] != "10.23.0.12" ||
							body["schedule_rule_id"] != "7" || body["port_rule_id"] != "0" {
							t.Errorf("the create sent %v", reqs[0])
						}
						return nil
					},
					mark,
				),
			},
			{
				// None: access control is off.
				Config: fakeConfig + `resource "cr1000_access_controls" "this" {
  rules = []
}`,
				Check: func(*tfstate.State) error {
					reqs := aclBodies(r, sent)
					if len(reqs) != 4 {
						t.Errorf("the change sent %v", reqs)
					}
					for _, req := range reqs {
						list, _ := req["body"].([]any)
						if req["type"] != "edit" || len(list) != 1 || list[0].(map[string]any)["type"] != "delete" { //nolint:forcetypeassert // a test fixture
							t.Errorf("a delete sent %v", req)
						}
					}
					defer r.Lock()()
					if n := len(r.Tables["accesscontrol"]); n != 0 {
						t.Errorf("%d rules remain", n)
					}
					return nil
				},
			},
		},
	})
}

// A name the router doesn't have fails, naming it, before anything is sent.
func TestAccessControlsResourceUnknownNames(t *testing.T) {
	for _, tc := range []struct{ rule, want string }{
		{`{ network_object = "Guests" }`, `no network object named "Guests"`},
		{`{ services = ["Gopher"] }`, `no named port rule "Gopher"`},
		{`{ schedule = "Weekends" }`, `no schedule rule named "Weekends"`},
		{`{ network_object = "Kids", device_ip = "10.23.0.12" }`, `Invalid Attribute Combination`},
	} {
		t.Run(tc.want, func(t *testing.T) {
			r := aclRouter()
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: withFakeRouter(t, r),
				Steps: []resource.TestStep{{
					Config:      fakeConfig + `resource "cr1000_access_controls" "this" { rules = [` + tc.rule + `] }`,
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
			if n := fwDBCount(r); n != 0 {
				t.Errorf("%d requests were sent", n)
			}
		})
	}
}

func TestAccessControlsResourceSnapshotImport(t *testing.T) {
	r := fakerouter.New()
	fwTables(r)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config:          fwImportConfig + `resource "cr1000_access_controls" "this" { rules = [] }`,
			ResourceName:    "cr1000_access_controls.this",
			ImportState:     true,
			ImportStateKind: resource.ImportBlockWithID,
			ImportStateId:   "cr1000",
		}},
	})
}
