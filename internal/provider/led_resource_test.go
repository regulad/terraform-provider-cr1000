// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

func TestLEDResource(t *testing.T) {
	r := fakerouter.New()
	r.Set(ledPage, "router_led_dim", "on")
	r.Set(ledPage, "router_led_timer", "0")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing.
				Config: fakeConfig + `resource "cr1000_led" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_led.this", "brightness", "on"),
					resource.TestCheckResourceAttr("cr1000_led.this", "timeout_minutes", "0"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				Config: fakeConfig + `resource "cr1000_led" "this" {
  brightness      = "dim"
  timeout_minutes = 5
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_led.this", "brightness", "dim"),
					func(*tfstate.State) error {
						if v := r.Get(ledPage, "router_led_dim"); v != "dim" {
							t.Errorf("router_led_dim = %q", v)
						}
						if v := r.Get(ledPage, "router_led_timer"); v != "5" {
							t.Errorf("router_led_timer = %q", v)
						}
						if f := lastForm(t, r); f.Action != "" || len(f.Set) != 2 {
							t.Errorf("the save sent %+v", f)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_led.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}
