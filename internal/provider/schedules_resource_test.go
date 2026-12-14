// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// scheduleTable makes r serve the schedule table as cgi_scheduler.js does,
// and keep it through db.cgi.
func scheduleTable(r *fakerouter.Router) {
	r.HandleTable("schedulerule", "id", false)
	r.Set(schedulerPage, "dummy", "")
	defer r.Lock()()
	r.ROD[schedulerPage] = map[string]any{
		"schedulerules": func() any { return map[string]any{"schedulerules": r.Rows("schedulerule")()} },
	}
}

func TestSchedulesResource(t *testing.T) {
	r := fakerouter.New()
	scheduleTable(r)
	r.Tables["schedulerule"] = []map[string]any{
		{"id": 7, "name": "Old", "type": 1, "schedules": []any{map[string]any{
			"day": "Mon", "times": []any{map[string]any{"start": "01:00", "end": "02:00"}},
		}}},
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// The table is the configuration's: Old goes, Bedtime comes.
				Config: fakeConfig + `resource "cr1000_schedules" "this" {
  rules = {
    Bedtime = {
      active  = true
      periods = [{ days = ["Mon", "Sun"], start = "21:00", end = "08:00" }]
    }
  }
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_schedules.this", "rules.%", "1"),
					resource.TestCheckResourceAttr("cr1000_schedules.this", "rules.Bedtime.periods.0.start", "21:00"),
					func(*tfstate.State) error {
						defer r.Lock()()
						rows := r.Tables["schedulerule"]
						if len(rows) != 1 || rows[0]["name"] != "Bedtime" || rows[0]["type"] != "1" {
							t.Errorf("the table holds %v", rows)
						}
						entries, _ := rows[0]["schedules"].([]any)
						if len(entries) != 1 {
							t.Fatalf("the rule holds %v", rows[0]["schedules"])
						}
						if s, _ := entries[0].(map[string]any); s["day"] != "Sun,Mon" {
							t.Errorf("the days were written as %v", s["day"])
						}
						return nil
					},
				),
			},
			{
				// A change updates the rule in place, keeping its id.
				Config: fakeConfig + `resource "cr1000_schedules" "this" {
  rules = {
    Bedtime = {
      active  = false
      periods = [{ days = ["Mon", "Sun"], start = "21:00", end = "08:00" }]
    }
  }
}`,
				Check: func(*tfstate.State) error {
					defer r.Lock()()
					last := r.DB[len(r.DB)-1]
					if last["type"] != "update" {
						t.Errorf("the change sent %v", last)
					}
					return nil
				},
			},
			{
				// No rules: schedules are off.
				Config: fakeConfig + `resource "cr1000_schedules" "this" {
  rules = {}
}`,
				Check: func(*tfstate.State) error {
					defer r.Lock()()
					if n := len(r.Tables["schedulerule"]); n != 0 {
						t.Errorf("%d rules remain", n)
					}
					return nil
				},
			},
		},
	})
}
