// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

func ethernetRouter() *fakerouter.Router {
	r := fakerouter.New()
	connSet(r, connPage, map[string]string{"eth_mtu_enable": "0", "eth_mtu": "1500"})
	connSet(r, connPortPage, map[string]string{
		"eth_port_speed0": "0", "eth_port_speed1": "0", "eth_port_speed2": "0",
		"eth_port_speed3": "0", "eth_port_speed4": "0", "eth_port_speed5": "0",
	})
	return r
}

func TestEthernetResource(t *testing.T) {
	r := ethernetRouter()
	seen := 0
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_ethernet" "this" {
  mtu_mode            = "automatic"
  wan_port_speed      = "auto"
  lan_10ge_port_speed = "auto"
  lan_port_1_speed    = "auto"
  lan_port_2_speed    = "auto"
}`,
				Check: connExpect(t, r, &seen),
			},
			{
				// Each page saves on its own; the port speeds name the changed
				// ports in the page's order.
				Config: fakeConfig + `resource "cr1000_ethernet" "this" {
  mtu_mode         = "manual"
  mtu              = 1492
  lan_port_2_speed = "100_full"
  wan_port_speed   = "2500_full"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_ethernet.this", "wan_port_speed", "2500_full"),
					connExpect(t, r, &seen,
						fakerouter.Form{Action: "ui_mtu_settings", Set: map[string]string{"eth_mtu": "1492", "eth_mtu_enable": "1"}},
						fakerouter.Form{Action: "ui_port_set_speed", Params: "5,3", Set: map[string]string{
							"eth_port_speed5": "6", "eth_port_speed3": "4",
						}},
					),
				),
			},
			{
				Config: fakeConfig + `resource "cr1000_ethernet" "this" {
  mtu_mode       = "dhcp"
  wan_port_speed = "auto"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_ethernet.this", "mtu"),
					connExpect(t, r, &seen,
						fakerouter.Form{Action: "ui_mtu_settings", Set: map[string]string{"eth_mtu_enable": "2"}},
						fakerouter.Form{Action: "ui_port_set_speed", Params: "5", Set: map[string]string{"eth_port_speed5": "0"}},
					),
				),
			},
			{
				ResourceName:      "cr1000_ethernet.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

// A port takes only the speeds its select offers.
func TestEthernetResourceSpeeds(t *testing.T) {
	r := ethernetRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config:      fakeConfig + `resource "cr1000_ethernet" "this" { lan_port_1_speed = "10000_full" }`,
			ExpectError: regexp.MustCompile(`lan_port_1_speed`),
		}},
	})
}
