// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// wifiQoSRouter is a fake router whose Wi-Fi Traffic Prioritization page
// holds what the CR1000B's snapshot does: no device.
func wifiQoSRouter() *fakerouter.Router {
	r := fakerouter.New()
	for _, n := range []string{"1", "2", "3"} {
		r.Set(wifiQoSPage, "qos_mac_"+n, "")
		r.Set(wifiQoSPage, "qos_disable"+n, "1")
		r.Set(wifiQoSPage, "qos_all_disable"+n, "1")
	}
	return r
}

func TestWifiQoSResource(t *testing.T) {
	r := wifiQoSRouter()
	var mark int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting the empty list writes nothing.
				Config: fakeConfig + `resource "cr1000_wifi_qos" "this" { devices = [] }`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wifi_qos.this", "devices.#", "0"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// Two devices, in priority order.
				Config: fakeConfig + `resource "cr1000_wifi_qos" "this" {
  devices = ["aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"]
}`,
				Check: func(*tfstate.State) error {
					wifiCheckForm(t, lastForm(t, r), "ui_qosGaming", "", map[string]string{
						"qos_mac_1": "aa:bb:cc:dd:ee:01", "qos_disable1": "0",
						"qos_mac_2": "aa:bb:cc:dd:ee:02", "qos_disable2": "0",
					})
					return nil
				},
			},
			{
				// Removing the first packs the list.
				Config: fakeConfig + `resource "cr1000_wifi_qos" "this" {
  devices = ["aa:bb:cc:dd:ee:02"]
}`,
				Check: func(*tfstate.State) error {
					wifiCheckForm(t, lastForm(t, r), "ui_qosGaming", "", map[string]string{
						"qos_mac_1": "aa:bb:cc:dd:ee:02",
						"qos_mac_2": "", "qos_disable2": "1",
					})
					return nil
				},
			},
			{
				ResourceName:      "cr1000_wifi_qos.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// None again.
				PreConfig: func() { mark = formCount(r) },
				Config:    fakeConfig + `resource "cr1000_wifi_qos" "this" { devices = [] }`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("emptying the list sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_qosGaming", "", map[string]string{"qos_mac_1": "", "qos_disable1": "1"})
					if v := r.Get(wifiQoSPage, "qos_mac_1"); v != "" {
						t.Errorf("qos_mac_1 = %q", v)
					}
					return nil
				},
			},
		},
	})
}
