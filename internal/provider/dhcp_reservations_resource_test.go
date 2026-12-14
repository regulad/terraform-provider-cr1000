// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"
)

func TestDHCPReservationsResource(t *testing.T) {
	r := dhcpRouter()
	// So that the add's companion key shows.
	r.Set(ipDistributionPage, "static_enable0", "0")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// No reservations, as the router has: nothing is written.
				Config: fakeConfig + `resource "cr1000_dhcp_reservations" "this" {
  reservations = []
}`,
				Check: func(*tfstate.State) error {
					if n := formCount(r); n != 0 {
						t.Errorf("adopting sent %d forms", n)
					}
					return nil
				},
			},
			{
				ResourceName:      "cr1000_dhcp_reservations.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// Adds take the first free slots and set static_enable0.
				Config: fakeConfig + `resource "cr1000_dhcp_reservations" "this" {
  reservations = [
    { mac = "AA:BB:CC:00:00:02", address = "10.23.2.11", host_name = "printer" },
    { mac = "AA:BB:CC:00:00:01", address = "10.23.2.10", host_name = "nas" },
  ]
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_dhcp_reservations.this", "reservations.#", "2"),
					func(*tfstate.State) error {
						checkForm(t, lastForm(t, r), "", "", map[string]string{
							"static_ip_0": "10.23.2.10", "static_mac_0": "AA:BB:CC:00:00:01", "static_name_0": "nas",
							"static_ip_1": "10.23.2.11", "static_mac_1": "AA:BB:CC:00:00:02", "static_name_1": "printer",
							"static_enable0": "1",
						})
						return nil
					},
				),
			},
			{
				// A changed address is rewritten in its slot.
				Config: fakeConfig + `resource "cr1000_dhcp_reservations" "this" {
  reservations = [
    { mac = "AA:BB:CC:00:00:02", address = "10.23.2.11", host_name = "printer" },
    { mac = "AA:BB:CC:00:00:01", address = "10.23.2.12", host_name = "nas" },
  ]
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{"static_ip_0": "10.23.2.12"})
					return nil
				},
			},
			{
				// A removed reservation's slot is blanked, not renumbered; the
				// device whose lease holds its address may take one.
				Config: fakeConfig + `resource "cr1000_dhcp_reservations" "this" {
  reservations = [
    { mac = "AA:BB:CC:00:00:02", address = "10.23.2.11", host_name = "printer" },
    { mac = "AA:BB:CC:00:00:40", address = "10.23.1.40", host_name = "phone" },
  ]
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{
						"static_ip_0": "10.23.1.40", "static_mac_0": "AA:BB:CC:00:00:40", "static_name_0": "phone",
					})
					if v := r.Get(ipDistributionPage, "static_mac_1"); v != "AA:BB:CC:00:00:02" {
						t.Errorf("slot 1 holds %q", v)
					}
					return nil
				},
			},
			{
				Config: fakeConfig + `resource "cr1000_dhcp_reservations" "this" {
  reservations = []
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{
						"static_ip_0": "", "static_mac_0": "", "static_name_0": "",
						"static_ip_1": "", "static_mac_1": "", "static_name_1": "",
					})
					return nil
				},
			},
		},
	})
}

// The page's refusals of a reservation.
func TestDHCPReservationsRefusals(t *testing.T) {
	r := dhcpRouter()
	one := func(mac, address, name string) string {
		return fakeConfig + `resource "cr1000_dhcp_reservations" "this" {
  reservations = [{ mac = "` + mac + `", address = "` + address + `", host_name = "` + name + `" }]
}`
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{Config: one("aa:bb:cc:00:00:01", "10.23.2.10", "nas"), ExpectError: regexp.MustCompile(`uppercase`)},
			{Config: one("AA:BB:CC:00:00:01", "10.23.2.120", "nas"), ExpectError: regexp.MustCompile(`managed devices`)},
			{Config: one("AA:BB:CC:00:00:01", "10.23.2.10", "n/a"), ExpectError: regexp.MustCompile(`may hold only`)},
			{Config: one("AA:BB:CC:00:00:01", "10.24.2.10", "nas"), ExpectError: regexp.MustCompile(`outside the LAN`)},
			{Config: one("AA:BB:CC:00:00:01", "10.23.1.40", "nas"), ExpectError: regexp.MustCompile(`leased to another device`)},
			{
				Config: fakeConfig + `resource "cr1000_dhcp_reservations" "this" {
  reservations = [
    { mac = "AA:BB:CC:00:00:01", address = "10.23.2.10", host_name = "nas" },
    { mac = "AA:BB:CC:00:00:02", address = "10.23.2.11", host_name = "NAS" },
  ]
}`,
				ExpectError: regexp.MustCompile(`host name NAS is in two`),
			},
		},
	})
}
