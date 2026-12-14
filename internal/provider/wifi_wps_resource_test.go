// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// wifiWPSRouter is a fake router whose WPS page holds what the CR1000B's
// snapshot does: WPS off, and no wps_5gl_enable. The router PIN's setting,
// which the snapshot redacts, is made up.
func wifiWPSRouter() *fakerouter.Router {
	r := fakerouter.New()
	r.Set(wifiWPSPage, "wps_24g_enable", "0")
	r.Set(wifiWPSPage, "wps_5gh_enable", "0")
	r.Set(wifiWPSPage, "wps_pin_router_enable", "deny")
	r.Set(wifiWPSPage, "wps_pin_client", "")
	r.Set(wifiWPSPage, "wps_status_config", " ")
	r.ROD[wifiWPSPage] = map[string]any{"wpspin": "00000000", "wps_status": " ", "wps_last_mac": " "}
	return r
}

func TestWifiWPSResource(t *testing.T) {
	r := wifiWPSRouter()
	var mark int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing.
				Config: fakeConfig + `resource "cr1000_wifi_wps" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wifi_wps.this", "enabled", "false"),
					resource.TestCheckResourceAttr("cr1000_wifi_wps.this", "router_pin_enabled", "false"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// The router's PIN is shown only while WPS is on.
				Config:      fakeConfig + `resource "cr1000_wifi_wps" "this" { router_pin_enabled = true }`,
				ExpectError: regexp.MustCompile(`only\s+while\s+WPS\s+is\s+on`),
			},
			{
				// Turning WPS on, then allowing the router's PIN: two
				// requests, in that order.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_wps" "this" {
  enabled            = true
  router_pin_enabled = true
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 2 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wps_restart", "", map[string]string{"wps_24g_enable": "1", "wps_5gh_enable": "1"})
					wifiCheckForm(t, forms[1], "ui_wireless_single", "", map[string]string{"wps_pin_router_enable": "allow"})
					return nil
				},
			},
			{
				// Turning WPS off with the PIN denied: the PIN first.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_wps" "this" {
  enabled            = false
  router_pin_enabled = false
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 2 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_single", "", map[string]string{"wps_pin_router_enable": "deny"})
					wifiCheckForm(t, forms[1], "ui_wps_restart", "", map[string]string{"wps_24g_enable": "0", "wps_5gh_enable": "0"})
					return nil
				},
			},
			{
				ResourceName:      "cr1000_wifi_wps.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}
