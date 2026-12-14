// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// coaxRouter holds a made-up MoCA password.
func coaxRouter() *fakerouter.Router {
	r := fakerouter.New()
	connSet(r, connPage, map[string]string{
		"coax_mtu_enable": "0", "coax_mtu": "1500", "moca_pw_enable0": "0", "moca_password0": "99999999999999",
	})
	return r
}

// coaxPasswordIs checks the router's password without printing it.
func coaxPasswordIs(t *testing.T, r *fakerouter.Router, want string) resource.TestCheckFunc {
	return func(*tfstate.State) error {
		if r.Get(connPage, "moca_password0") != want {
			t.Error("the router's MoCA password isn't the expected one")
		}
		return nil
	}
}

func TestCoaxResource(t *testing.T) {
	r := coaxRouter()
	seen := 0
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_coax" "this" {
  mtu_mode        = "automatic"
  privacy_enabled = false
}`,
				Check: connExpect(t, r, &seen),
			},
			{
				Config: fakeConfig + `resource "cr1000_coax" "this" {
  privacy_enabled     = true
  password_wo         = "123456789012"
  password_wo_version = 1
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_coax.this", "password_wo"),
					coaxPasswordIs(t, r, "123456789012"),
					connExpect(t, r, &seen, fakerouter.Form{Action: "ui_mtu_settings", Set: map[string]string{
						"moca_pw_enable0": "1", "moca_password0": "123456789012",
					}}),
				),
			},
			{
				// Privacy off leaves the password.
				Config: fakeConfig + `resource "cr1000_coax" "this" {
  privacy_enabled     = false
  password_wo_version = 1
}`,
				Check: resource.ComposeTestCheckFunc(
					coaxPasswordIs(t, r, "123456789012"),
					connExpect(t, r, &seen, fakerouter.Form{Action: "ui_mtu_settings", Set: map[string]string{"moca_pw_enable0": "0"}}),
				),
			},
			{
				// And on again reuses it; the same password under a new version
				// isn't rewritten.
				Config: fakeConfig + `resource "cr1000_coax" "this" {
  privacy_enabled     = true
  password_wo         = "123456789012"
  password_wo_version = 2
  mtu_mode            = "manual"
  mtu                 = 1450
}`,
				Check: connExpect(t, r, &seen, fakerouter.Form{Action: "ui_mtu_settings", Set: map[string]string{
					"moca_pw_enable0": "1", "coax_mtu": "1450", "coax_mtu_enable": "1",
				}}),
			},
			{
				ResourceName:            "cr1000_coax.this",
				ImportState:             true,
				ImportStateId:           "cr1000",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"password_wo_version"},
			},
		},
	})
}

func TestCoaxResourceRefusals(t *testing.T) {
	r := coaxRouter()
	r.Set(connPage, "moca_password0", "")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_coax" "this" { password_wo = "12345" }`,
				ExpectError: regexp.MustCompile(`12 to 17 digits`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_coax" "this" { privacy_enabled = true }`,
				ExpectError: regexp.MustCompile(`set\s+password_wo`),
			},
			{
				Config: fakeConfig + `resource "cr1000_coax" "this" {
  privacy_enabled = false
  password_wo     = "123456789012"
}`,
				ExpectError: regexp.MustCompile(`only with privacy_enabled`),
			},
		},
	})
	if n := formCount(r); n != 0 {
		t.Errorf("the refusals sent %d forms", n)
	}
}
