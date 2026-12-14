// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// ntpRouter serves cgi_ntp.js as the CR1000B in the snapshot does.
func ntpRouter() *fakerouter.Router {
	r := fakerouter.New()
	r.Set(ntpPage, "ntp_enable", "1")
	r.Set(ntpPage, "ntp_server_idx",
		"0.north-america.pool.ntp.org|cpe-ntpr.verizon.com|cpe-ntpb.verizon.com|cpe-ntpa.verizon.com|1.north-america.pool.ntp.org")
	r.Set(ntpPage, "ntp_time_zone", "EST5EDT,M3.2.0,M11.1.0")
	r.Set(ntpPage, "ntp_zone_name", "America/New_York")
	defer r.Lock()()
	r.ROD[ntpPage] = map[string]any{
		"gnMaxNtpTimeServer": "5",
		"rt_wan":             "ETHWAN",
		"szLocalTime":        "2026-12-13T22:21:07",
	}
	return r
}

func TestDateTimeResource(t *testing.T) {
	r := ntpRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing; the hidden pool
				// servers aren't listed.
				Config: fakeConfig + `resource "cr1000_date_time" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_date_time.this", "time_zone", "eastern_time"),
					resource.TestCheckResourceAttr("cr1000_date_time.this", "automatic_update", "true"),
					resource.TestCheckResourceAttr("cr1000_date_time.this", "time_servers.#", "3"),
					resource.TestCheckResourceAttr("cr1000_date_time.this", "time_servers.0", "cpe-ntpr.verizon.com"),
					resource.TestCheckResourceAttr("cr1000_date_time.this", "time_servers.2", "cpe-ntpa.verizon.com"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// The zone, the switch and the servers each save on their
				// own, as the page saves them.
				Config: fakeConfig + `resource "cr1000_date_time" "this" {
  time_zone        = "pacific_time"
  automatic_update = false
  time_servers     = ["a.example.com", "b.example.com", "c.example.com"]
}`,
				Check: func(*tfstate.State) error {
					defer r.Lock()()
					if len(r.Forms) != 3 {
						t.Fatalf("the change sent %d forms: %+v", len(r.Forms), r.Forms)
					}
					want := []map[string]string{
						{"ntp_time_zone": "PST8PDT,M3.2.0,M11.1.0", "ntp_zone_name": "America/Los_Angeles"},
						{"ntp_enable": "0"},
						{"ntp_server_idx": "0.north-america.pool.ntp.org|a.example.com|b.example.com|c.example.com|1.north-america.pool.ntp.org"},
					}
					for i, f := range r.Forms {
						if f.Action != "ui_ntp_schedule" || f.Params != "" || !sameSet(f.Set, want[i]) {
							t.Errorf("form %d is %+v, want %v", i, f, want[i])
						}
					}
					return nil
				},
			},
			{
				ResourceName:      "cr1000_date_time.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

// The page's checks: at least three servers, no more than the router takes,
// and none the page would hide where it lands.
func TestDateTimeServerChecks(t *testing.T) {
	r := ntpRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_date_time" "this" { time_servers = ["a.example.com", "b.example.com"] }`,
				ExpectError: regexp.MustCompile(`at least 3`),
			},
			{
				Config: fakeConfig + `resource "cr1000_date_time" "this" {
  time_servers = ["a.example.com", "b.example.com", "c.example.com", "d.example.com"]
}`,
				ExpectError: regexp.MustCompile(`takes 5 NTP servers in all`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_date_time" "this" { time_servers = ["a.example.com", "b example", "c.example.com"] }`,
				ExpectError: regexp.MustCompile(`host name or address`),
			},
			{
				// Without the hidden first entry, a first server of
				// 0.north-america.pool.ntp.org would be hidden.
				PreConfig: func() { r.Set(ntpPage, "ntp_server_idx", "x.example.com|y.example.com|z.example.com") },
				Config: fakeConfig + `resource "cr1000_date_time" "this" {
  time_servers = ["0.north-america.pool.ntp.org", "b.example.com", "c.example.com"]
}`,
				ExpectError: regexp.MustCompile(`the page hides`),
			},
		},
	})
	if n := formCount(r); n != 0 {
		t.Errorf("refused changes sent %d forms", n)
	}
}

// Importing the snapshot's settings with them written out plans nothing.
func TestDateTimeImportSnapshot(t *testing.T) {
	r := ntpRouter()
	config := fakeConfig + `resource "cr1000_date_time" "this" {
  time_zone        = "eastern_time"
  automatic_update = true
  time_servers     = ["cpe-ntpr.verizon.com", "cpe-ntpb.verizon.com", "cpe-ntpa.verizon.com"]
}`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps:                    importPlanSteps("cr1000_date_time.this", "cr1000", config),
	})
	if n := formCount(r); n != 0 {
		t.Errorf("importing sent %d forms", n)
	}
}
