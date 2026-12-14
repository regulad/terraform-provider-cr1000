// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

func guestRouter() *fakerouter.Router {
	r := fakerouter.New()
	r.Set("wifi_guest", "Wireless_enable24G", "1")
	r.Set("wifi_guest", "guest_enable", "0")
	r.Set("wifi_guest", "guest_ssid", "Guests")
	r.Set("wifi_guest", "guest_security", "wpa2")
	r.Set("wifi_guest", "guest_password", "old-passphrase")
	return r
}

func TestWifiGuestResource(t *testing.T) {
	r := guestRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// The passphrase is written at creation, and never stored.
				Config: fakeConfig + `resource "cr1000_wifi_guest" "this" {
  enabled       = true
  ssid          = "Visitors"
  passphrase_wo = "new-passphrase"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wifi_guest.this", "enabled", "true"),
					resource.TestCheckResourceAttr("cr1000_wifi_guest.this", "security", "wpa2"),
					resource.TestCheckNoResourceAttr("cr1000_wifi_guest.this", "passphrase_wo"),
					func(*tfstate.State) error {
						f := lastForm(t, r)
						if f.Action != "ui_wireless_singleradio" || f.Params != "1" {
							t.Errorf("the save sent action %q, params %q", f.Action, f.Params)
						}
						if f.Set["guest_password"] != "new-passphrase" || f.Set["guest_ssid"] != "Visitors" || f.Set["guest_enable"] != "1" {
							t.Errorf("the save set %v", f.Set)
						}
						return nil
					},
				),
			},
			{
				// A new passphrase without a new version isn't written.
				Config: fakeConfig + `resource "cr1000_wifi_guest" "this" {
  enabled       = true
  ssid          = "Visitors"
  passphrase_wo = "newer-passphrase"
}`,
				Check: func(*tfstate.State) error {
					if v := r.Get("wifi_guest", "guest_password"); v != "new-passphrase" {
						t.Errorf("guest_password changed without a version")
					}
					return nil
				},
			},
			{
				Config: fakeConfig + `resource "cr1000_wifi_guest" "this" {
  enabled               = true
  ssid                  = "Visitors"
  passphrase_wo         = "newer-passphrase"
  passphrase_wo_version = 2
}`,
				Check: func(*tfstate.State) error {
					if v := r.Get("wifi_guest", "guest_password"); v != "newer-passphrase" {
						t.Errorf("guest_password wasn't written with a new version")
					}
					return nil
				},
			},
		},
	})
}

// The guest network can't be turned on while the 2.4 GHz radio is off, as
// the page refuses it.
func TestWifiGuestNeedsRadio(t *testing.T) {
	r := guestRouter()
	r.Set("wifi_guest", "Wireless_enable24G", "0")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config:      fakeConfig + `resource "cr1000_wifi_guest" "this" { enabled = true }`,
			ExpectError: regexp.MustCompile(`2.4 GHz radio is off`),
		}},
	})
}

// An invalid passphrase is refused without being shown.
func TestWifiGuestPassphraseNotShown(t *testing.T) {
	r := guestRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config:      fakeConfig + `resource "cr1000_wifi_guest" "this" { passphrase_wo = "short" }`,
			ExpectError: regexp.MustCompile(`(?s)The value must be 8 to 63 printable ASCII characters`),
		}},
	})
}
