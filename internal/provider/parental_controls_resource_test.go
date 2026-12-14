// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// parentalRouter serves cgi_parental.js with hnp as HNP_Enable, and keeps
// the profiles through db.cgi: parentalrule's requests, and the list's
// switch, multi_parentalrule.
func parentalRouter(hnp string) *fakerouter.Router {
	r := fakerouter.New()
	r.HandleTable("parentalrule", "uuid", true)
	defer r.Lock()()
	r.Tables["parentalrule"] = []map[string]any{}
	r.ROD[parentalPage] = map[string]any{
		"parentalrules":   func() any { return map[string]any{"parentalrules": r.Rows("parentalrule")()} },
		"HNP_Enable":      hnp,
		"HNP_Applink":     "https://home.verizon.com/ds?src=rgui",
		"HNP_Title":       "Digital Secure Home and Parental Controls",
		"HNP_Description": "Scan the QR code.",
	}
	r.OnDB = func(r *fakerouter.Router, req map[string]any) error {
		list, _ := req["body"].([]any)
		if req["to"] != "multi_parentalrule" || req["type"] != "update" || len(list) == 0 {
			return fmt.Errorf("no table for %v", req)
		}
		for _, it := range list {
			item, _ := it.(map[string]any)
			found := false
			for _, row := range r.Tables["parentalrule"] {
				if row["uuid"] == item["uuid"] {
					row["enable"], found = item["enable"], true
				}
			}
			if !found {
				return fmt.Errorf("no profile %v", item["uuid"])
			}
		}
		return nil
	}
	return r
}

func TestParentalControlsResource(t *testing.T) {
	r := parentalRouter("0")
	func() {
		defer r.Lock()()
		r.Tables["parentalrule"] = []map[string]any{{
			"uuid": "uuid-1", "enable": 1, "name": "Old", "mac": []any{"aa:bb:cc:dd:ee:01"}, "type": "2",
			"keyword": []any{}, "website": []any{},
			"schedule_day": parentalAllDays, "schedule_start": "00:00", "schedule_end": "00:00",
		}}
	}()
	var sent int
	mark := func(*tfstate.State) error { sent = fwDBCount(r); return nil }
	since := func() []map[string]any {
		defer r.Lock()()
		return append([]map[string]any(nil), r.DB[sent:]...)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting the router's profile, written out, writes nothing:
				// a stored type "2" is off, and every day from 00:00 to 00:00
				// is always.
				Config: fakeConfig + `resource "cr1000_parental_controls" "this" {
  profiles = {
    Old = { internet = "off", devices = ["aa:bb:cc:dd:ee:01"] }
  }
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_parental_controls.this", "profiles.Old.enabled", "true"),
					resource.TestCheckNoResourceAttr("cr1000_parental_controls.this", "profiles.Old.schedule"),
					func(*tfstate.State) error {
						if n := fwDBCount(r); n != 0 {
							t.Errorf("adopting sent %d requests", n)
						}
						return nil
					},
				),
			},
			{
				// Old goes; Bedtime comes, off.
				Config: fakeConfig + `resource "cr1000_parental_controls" "this" {
  profiles = {
    Bedtime = {
      enabled  = false
      internet = "off"
      devices  = ["aa:bb:cc:dd:ee:02", "aa:bb:cc:dd:ee:01"]
      websites = ["school.example.org"]
      keywords = ["homework"]
      schedule = { days = ["Tue", "Sun", "Mon"], start = "21:00", end = "08:00" }
    }
  }
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_parental_controls.this", "profiles.Bedtime.enabled", "false"),
					func(*tfstate.State) error {
						reqs := since()
						if len(reqs) != 2 {
							t.Fatalf("the change sent %v", reqs)
						}
						del, _ := reqs[0]["body"].(map[string]any)
						if reqs[0]["type"] != "delete" || reqs[0]["to"] != "parentalrule" || del["uuid"] != "uuid-1" || len(del) != 1 {
							t.Errorf("the delete sent %v", reqs[0])
						}
						body := map[string]any{}
						for k, v := range reqs[1]["body"].(map[string]any) { //nolint:forcetypeassert // a test fixture
							// HandleTable gives the recorded row its uuid.
							if k != "uuid" {
								body[k] = v
							}
						}
						data, _ := json.Marshal(body)
						want := `{"description":"","enable":0,"keyword":["homework"],"mac":["aa:bb:cc:dd:ee:01","aa:bb:cc:dd:ee:02"],` +
							`"name":"Bedtime","schedule_day":"Sun,Mon,Tue","schedule_end":"08:00","schedule_start":"21:00",` +
							`"schedule_type":"0","type":"1","website":["school.example.org"]}`
						if reqs[1]["type"] != "create" || string(data) != want {
							t.Errorf("the create sent %v %s", reqs[1]["type"], data)
						}
						return nil
					},
					mark,
				),
			},
			{
				// On, and Internet on: an update without enable, then the
				// list's switch.
				Config: fakeConfig + `resource "cr1000_parental_controls" "this" {
  profiles = {
    Bedtime = {
      internet = "on"
      devices  = ["aa:bb:cc:dd:ee:02", "aa:bb:cc:dd:ee:01"]
      websites = ["school.example.org"]
      keywords = ["homework"]
      schedule = { days = ["Tue", "Sun", "Mon"], start = "21:00", end = "08:00" }
    }
  }
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_parental_controls.this", "profiles.Bedtime.enabled", "true"),
					func(*tfstate.State) error {
						reqs := since()
						if len(reqs) != 2 {
							t.Fatalf("the change sent %v", reqs)
						}
						body, _ := reqs[0]["body"].(map[string]any)
						if _, ok := body["enable"]; ok || reqs[0]["type"] != "update" || reqs[0]["to"] != "parentalrule" ||
							body["type"] != "0" || !strings.HasPrefix(fmt.Sprint(body["uuid"]), "uuid-") {
							t.Errorf("the update sent %v", reqs[0])
						}
						list, _ := reqs[1]["body"].([]any)
						if reqs[1]["type"] != "update" || reqs[1]["to"] != "multi_parentalrule" || len(list) != 1 ||
							list[0].(map[string]any)["enable"] != float64(1) { //nolint:forcetypeassert // a test fixture
							t.Errorf("the switch sent %v", reqs[1])
						}
						return nil
					},
					mark,
				),
			},
			{
				ResourceName:      "cr1000_parental_controls.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// None: parental controls are off.
				Config: fakeConfig + `resource "cr1000_parental_controls" "this" {
  profiles = {}
}`,
				Check: func(*tfstate.State) error {
					defer r.Lock()()
					if n := len(r.Tables["parentalrule"]); n != 0 {
						t.Errorf("%d profiles remain", n)
					}
					return nil
				},
			},
		},
	})
}

// With HNP_Enable "1", as on the CR1000B, reading works and no profiles
// adopt quietly, but a plan that would change the profiles fails, whether
// it adopts or updates them.
func TestParentalControlsResourceManagedElsewhere(t *testing.T) {
	const profile = `resource "cr1000_parental_controls" "this" {
  profiles = { Kids = { internet = "off", devices = ["aa:bb:cc:dd:ee:01"] } }
}`
	r := parentalRouter("1")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + profile,
				ExpectError: regexp.MustCompile(`managed elsewhere`),
			},
			{
				Config: fakeConfig + `resource "cr1000_parental_controls" "this" { profiles = {} }`,
				Check:  resource.TestCheckResourceAttr("cr1000_parental_controls.this", "profiles.%", "0"),
			},
			{
				Config:      fakeConfig + profile,
				ExpectError: regexp.MustCompile(`managed elsewhere`),
			},
		},
	})
	if n := fwDBCount(r); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

// Writing refuses too, should HNP_Enable turn "1" after the plan.
func TestParentalControlsWritesRefuseManagedElsewhere(t *testing.T) {
	res, ok := NewParentalControlsResource().(parentalControlsResource)
	if !ok {
		t.Fatal("not a parentalControlsResource")
	}
	page, err := client.ParsePage([]byte(`addROD("HNP_Enable", "1"); addROD("parentalrules", {"parentalrules": []});`))
	if err != nil {
		t.Fatal(err)
	}
	plan := &parentalControlsModel{Profiles: types.MapValueMust(parentalProfileType, map[string]attr.Value{
		"Kids": parentalProfile{Enabled: true, Internet: "off", Devices: []string{"aa:bb:cc:dd:ee:01"}, Always: true}.value(),
	})}
	if _, err := res.writes(pages{parentalPage: page}, plan, nil, nil); err == nil || !strings.Contains(err.Error(), "Verizon Home app") {
		t.Errorf("writes returned %v", err)
	}
}

// What the page refuses: a device in two profiles, and Always written out.
func TestParentalControlsResourceValidation(t *testing.T) {
	r := parentalRouter("0")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_parental_controls" "this" {
  profiles = {
    A = { internet = "off", devices = ["aa:bb:cc:dd:ee:01"] }
    B = { internet = "on", devices = ["aa:bb:cc:dd:ee:01"] }
  }
}`,
				ExpectError: regexp.MustCompile(`A device is in two profiles`),
			},
			{
				Config: fakeConfig + `resource "cr1000_parental_controls" "this" {
  profiles = {
    A = {
      internet = "off"
      devices  = ["aa:bb:cc:dd:ee:01"]
      schedule = { days = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"], start = "00:00", end = "00:00" }
    }
  }
}`,
				ExpectError: regexp.MustCompile(`A schedule of always`),
			},
		},
	})
}

func TestParentalControlsResourceSnapshotImport(t *testing.T) {
	r := parentalRouter("1")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config:          fwImportConfig + `resource "cr1000_parental_controls" "this" { profiles = {} }`,
			ResourceName:    "cr1000_parental_controls.this",
			ImportState:     true,
			ImportStateKind: resource.ImportBlockWithID,
			ImportStateId:   "cr1000",
		}},
	})
}
