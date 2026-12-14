// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// fwPortRules are some of the CR1000B's built-in port rules, as its snapshot
// lists them, and an unnamed one, which no service list shows.
var fwPortRules = []map[string]any{
	{"id": 1, "name": "FTP", "description": "File Transfer", "used": 0, "ports": []any{}},
	{"id": 2, "name": "HTTP", "description": "Web Server", "used": 0, "ports": []any{}},
	{"id": 3, "name": "HTTPS", "description": "Secured Web Server", "used": 0, "ports": []any{}},
	{"id": 10, "name": "Telnet", "description": "", "used": 0, "ports": []any{}},
	{"id": 13, "name": "", "description": "", "used": 0, "ports": []any{}},
}

// fwTables makes r serve the network object, access control and schedule
// tables on cgi_network_object.js and cgi_firewall_access_control.js, and
// keep them through db.cgi as the router is taken to: network object items
// get ids of their own, an update keeps the items it names by id, drops
// those sent as {id} alone and adds those without an id, and an access
// control rule given new_devices gets an unnamed network object for it.
func fwTables(r *fakerouter.Router) {
	r.HandleTable("schedulerule", "id", false)
	defer r.Lock()()
	for _, table := range []string{"netobj", "accesscontrol", "schedulerule"} {
		r.Tables[table] = []map[string]any{}
	}
	netobjs := func() any { return map[string]any{"networkobjs": r.Rows("netobj")()} }
	rules := func() any { return map[string]any{"accesscontrols": r.Rows("accesscontrol")()} }
	r.ROD[networkObjectPage] = map[string]any{"netobjs": netobjs, "accesscontrols": rules}
	r.ROD[aclPage] = map[string]any{
		"accesscontrols": rules,
		"netobjs":        netobjs,
		"portrules":      map[string]any{"portrules": fwPortRules},
		"schedulerules":  func() any { return map[string]any{"schedulerules": r.Rows("schedulerule")()} },
		"szLocalTime":    "2026-12-13T22:21:03",
	}
	next := 500
	newID := func() int { next++; return next }
	find := func(table string, id any) int {
		for i, row := range r.Tables[table] {
			if fmt.Sprint(row["id"]) == fmt.Sprint(id) {
				return i
			}
		}
		return -1
	}
	r.OnDB = func(r *fakerouter.Router, sent map[string]any) error {
		// A copy, so that r.DB keeps the request as it was sent.
		var req map[string]any
		data, _ := json.Marshal(sent)
		if err := json.Unmarshal(data, &req); err != nil {
			return err
		}
		to, _ := req["to"].(string)
		op, _ := req["type"].(string)
		switch {
		case to == "netobj" && op == "create":
			body, _ := req["body"].(map[string]any)
			items, _ := body["items"].([]any)
			for _, it := range items {
				it.(map[string]any)["id"] = newID() //nolint:forcetypeassert // a test fixture
			}
			body["id"] = newID()
			r.Tables["netobj"] = append(r.Tables["netobj"], body)
		case to == "netobj" && op == "update":
			body, _ := req["body"].(map[string]any)
			i := find("netobj", body["id"])
			if i < 0 {
				return fmt.Errorf("no network object %v", body["id"])
			}
			var items []any
			sent, _ := body["items"].([]any)
			for _, it := range sent {
				item, _ := it.(map[string]any)
				switch _, typed := item["type"]; {
				case !typed:
					continue // Removed.
				case item["id"] == nil:
					item["id"] = newID()
				}
				items = append(items, item)
			}
			r.Tables["netobj"][i] = map[string]any{"id": body["id"], "name": body["name"], "items": items}
		case to == "multi_netobj" && op == "delete":
			list, _ := req["body"].([]any)
			for _, it := range list {
				item, _ := it.(map[string]any)
				i := find("netobj", item["id"])
				if i < 0 {
					return fmt.Errorf("no network object %v", item["id"])
				}
				r.Tables["netobj"] = append(r.Tables["netobj"][:i], r.Tables["netobj"][i+1:]...)
			}
		case to == "accesscontrol" && (op == "create" || op == "update"):
			body, _ := req["body"].(map[string]any)
			for _, key := range []string{"enable", "netobj_id", "port_rule_id", "schedule_rule_id", "new_devices"} {
				if _, ok := body[key]; !ok {
					return fmt.Errorf("an access control rule without %s", key)
				}
			}
			if ip, _ := body["new_devices"].(string); ip != "" {
				id := newID()
				r.Tables["netobj"] = append(r.Tables["netobj"], map[string]any{"id": id, "name": "", "items": []any{
					map[string]any{"id": newID(), "type": 1, "field1": ip, "field2": "", "field3": ""},
				}})
				body["netobj_id"] = fmt.Sprint(id)
			}
			delete(body, "new_devices")
			if op == "create" {
				body["id"] = newID()
				r.Tables["accesscontrol"] = append(r.Tables["accesscontrol"], body)
				return nil
			}
			i := find("accesscontrol", body["id"])
			if i < 0 {
				return fmt.Errorf("no access control rule %v", body["id"])
			}
			r.Tables["accesscontrol"][i] = body
		case to == "accesscontrol" && op == "edit":
			list, _ := req["body"].([]any)
			for _, it := range list {
				item, _ := it.(map[string]any)
				i := find("accesscontrol", item["id"])
				if item["type"] != "delete" || i < 0 {
					return fmt.Errorf("an edit of %v", item)
				}
				r.Tables["accesscontrol"] = append(r.Tables["accesscontrol"][:i], r.Tables["accesscontrol"][i+1:]...)
			}
		default:
			return fmt.Errorf("no table %s for %s", to, op)
		}
		return nil
	}
}

// fwLastDB returns the fake router's last db.cgi request.
func fwLastDB(t *testing.T, r *fakerouter.Router) map[string]any {
	t.Helper()
	defer r.Lock()()
	if len(r.DB) == 0 {
		t.Fatal("no db.cgi request was sent")
	}
	return r.DB[len(r.DB)-1]
}

func fwDBCount(r *fakerouter.Router) int {
	defer r.Lock()()
	return len(r.DB)
}

func TestNetworkObjectsResource(t *testing.T) {
	r := fakerouter.New()
	fwTables(r)
	func() {
		defer r.Lock()()
		r.Tables["netobj"] = []map[string]any{
			{"id": 3, "name": "Old", "items": []any{map[string]any{"id": 4, "type": 5, "field1": "printer", "field2": "", "field3": ""}}},
			// An unnamed object, as Access Control makes: never this resource's.
			{"id": 5, "name": "", "items": []any{map[string]any{"id": 6, "type": 1, "field1": "10.23.0.9"}}},
		}
	}()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting the router's objects, written out, writes nothing.
				Config: fakeConfig + `resource "cr1000_network_objects" "this" {
  objects = {
    Old = { items = [{ host_name = "printer" }] }
  }
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_network_objects.this", "objects.%", "1"),
					func(*tfstate.State) error {
						if n := fwDBCount(r); n != 0 {
							t.Errorf("adopting sent %d requests", n)
						}
						return nil
					},
				),
			},
			{
				// Old goes, Kids comes with every kind of item.
				Config: fakeConfig + `resource "cr1000_network_objects" "this" {
  objects = {
    Kids = {
      items = [
        { ip_address = "10.23.2.10" },
        { ip_subnet = "10.23.4.0/24" },
        { ip_range = { from = "10.23.5.1", to = "10.23.5.9" } },
        { mac_address = "AA:BB:CC:DD:EE:FF" },
        { host_name = "tablet" },
        { dhcp_option = { option = "vendor_class_id", value = "android-dhcp-14" } },
      ]
    }
  }
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_network_objects.this", "objects.Kids.items.#", "6"),
					func(*tfstate.State) error {
						defer r.Lock()()
						if len(r.DB) != 2 {
							t.Fatalf("the change sent %v", r.DB)
						}
						create, del := r.DB[0], r.DB[1]
						body, _ := create["body"].(map[string]any)
						if create["type"] != "create" || create["to"] != "netobj" || body["name"] != "Kids" {
							t.Errorf("the create sent %v", create)
						}
						items, _ := body["items"].([]any)
						for _, it := range items {
							item, _ := it.(map[string]any)
							if _, ok := item["id"]; ok {
								t.Errorf("a new item carries an id: %v", item)
							}
							switch item["type"] {
							case float64(2):
								if item["field1"] != "10.23.4.0" || item["field2"] != float64(24) {
									t.Errorf("the subnet item is %v", item)
								}
							case float64(4):
								if item["field1"] != "0" || item["field2"] != "AA:BB:CC:DD:EE:FF" || item["field3"] != "FF:FF:FF:FF:FF:FF" {
									t.Errorf("the MAC item is %v", item)
								}
							case float64(6):
								if item["field1"] != "1" || item["field2"] != "android-dhcp-14" {
									t.Errorf("the DHCP option item is %v", item)
								}
							}
						}
						list, _ := del["body"].([]any)
						if del["type"] != "delete" || del["to"] != "multi_netobj" || len(list) != 1 ||
							fmt.Sprint(list[0].(map[string]any)["id"]) != "3" { //nolint:forcetypeassert // a test fixture
							t.Errorf("the delete sent %v", del)
						}
						if len(r.Tables["netobj"]) != 2 {
							t.Errorf("the table holds %v", r.Tables["netobj"])
						}
						return nil
					},
				),
			},
			{
				// One item replaced: an update keeping the object's id and the
				// other items' ids.
				Config: fakeConfig + `resource "cr1000_network_objects" "this" {
  objects = {
    Kids = {
      items = [
        { ip_address = "10.23.2.11" },
        { ip_subnet = "10.23.4.0/24" },
        { ip_range = { from = "10.23.5.1", to = "10.23.5.9" } },
        { mac_address = "AA:BB:CC:DD:EE:FF" },
        { host_name = "tablet" },
        { dhcp_option = { option = "vendor_class_id", value = "android-dhcp-14" } },
      ]
    }
  }
}`,
				Check: func(*tfstate.State) error {
					last := fwLastDB(t, r)
					body, _ := last["body"].(map[string]any)
					items, _ := body["items"].([]any)
					if last["type"] != "update" || last["to"] != "netobj" || body["id"] == nil || len(items) != 7 {
						t.Fatalf("the change sent %v", last)
					}
					removed, kept, added := 0, 0, 0
					for _, it := range items {
						item, _ := it.(map[string]any)
						_, hasID := item["id"]
						_, hasType := item["type"]
						switch {
						case hasID && !hasType:
							removed++
						case hasID:
							kept++
						default:
							added++
						}
					}
					if removed != 1 || kept != 5 || added != 1 {
						t.Errorf("the update removed %d, kept %d and added %d items", removed, kept, added)
					}
					return nil
				},
			},
			{
				ResourceName:      "cr1000_network_objects.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// None: every named object goes, and the unnamed one stays.
				Config: fakeConfig + `resource "cr1000_network_objects" "this" {
  objects = {}
}`,
				Check: func(*tfstate.State) error {
					defer r.Lock()()
					if rows := r.Tables["netobj"]; len(rows) != 1 || rows[0]["name"] != "" {
						t.Errorf("the table holds %v", rows)
					}
					return nil
				},
			},
		},
	})
}

// An object a rule uses can't be deleted, as the page refuses it.
func TestNetworkObjectsResourceInUse(t *testing.T) {
	r := fakerouter.New()
	fwTables(r)
	func() {
		defer r.Lock()()
		r.Tables["netobj"] = []map[string]any{
			{"id": 3, "name": "Kids", "items": []any{map[string]any{"id": 4, "type": 1, "field1": "10.23.2.10", "field2": "", "field3": ""}}},
		}
		r.Tables["accesscontrol"] = []map[string]any{
			{"id": 8, "enable": 1, "netobj_id": "3", "port_rule_id": "0", "schedule_rule_id": 0},
		}
	}()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_network_objects" "this" { objects = {} }`,
				ExpectError: regexp.MustCompile(`in use by access control rule 8`),
			},
			{
				Config: fakeConfig + `resource "cr1000_network_objects" "this" {
  objects = { Kids = { items = [{ ip_address = "10.23.2.10", host_name = "tablet" }] } }
}`,
				ExpectError: regexp.MustCompile(`An item sets exactly one kind`),
			},
		},
	})
}

func TestNetworkObjectsResourceSnapshotImport(t *testing.T) {
	r := fakerouter.New()
	fwTables(r)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config:          fwImportConfig + `resource "cr1000_network_objects" "this" { objects = {} }`,
			ResourceName:    "cr1000_network_objects.this",
			ImportState:     true,
			ImportStateKind: resource.ImportBlockWithID,
			ImportStateId:   "cr1000",
		}},
	})
}
