// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// dhcpRouter is a router whose cgi_ip_distribution.js holds what the
// CR1000B's does: the DHCP server off, a pool in a /20 LAN, and no
// reservations in its 128 slots.
func dhcpRouter() *fakerouter.Router {
	r := fakerouter.New()
	for k, v := range map[string]string{
		"net_name": "Network (Home/Office)", "lan_ip": "10.23.0.1", "lan_mask": "255.255.240.0",
		"dhcp_enable0": "0", "dhcp_enable1": "0", "dhcp_enable2": "0", "dhcp_enable3": "0",
		"dhcp_start_ip": "10.23.1.2", "dhcp_end_ip": "10.23.1.254", "dhcp_wins_server": "0.0.0.0",
		"dhcp_lease_time": "1440", "wan_br_enable": "0",
		"static_enable0": "1", "static_enable1": "0", "static_enable2": "0",
	} {
		r.Set(ipDistributionPage, k, v)
	}
	for n := range staticSlots {
		for _, k := range []string{"static_mac_", "static_ip_", "static_name_"} {
			r.Set(ipDistributionPage, slotKey(k, n), "")
		}
	}
	defer r.Lock()()
	r.ROD[ipDistributionPage] = map[string]any{
		"dump_dhcp_leases":  [][]string{{"phone", "10.23.1.40", "aa:bb:cc:00:00:40", "3600"}},
		"known_device_list": map[string]any{},
	}
	return r
}

func TestDHCPResource(t *testing.T) {
	r := dhcpRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing.
				Config: fakeConfig + `resource "cr1000_dhcp" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_dhcp.this", "enabled", "false"),
					resource.TestCheckResourceAttr("cr1000_dhcp.this", "lease_minutes", "1440"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_dhcp.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// Turning the server on writes all four dhcp_enable keys.
				Config: fakeConfig + `resource "cr1000_dhcp" "this" {
  enabled       = true
  start_address = "10.23.1.10"
  end_address   = "10.23.1.99"
  lease_minutes = 720
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{
						"dhcp_enable0": "1", "dhcp_enable1": "1", "dhcp_enable2": "1", "dhcp_enable3": "1",
						"dhcp_start_ip": "10.23.1.10", "dhcp_end_ip": "10.23.1.99", "dhcp_lease_time": "720",
					})
					return nil
				},
			},
			{
				Config: fakeConfig + `resource "cr1000_dhcp" "this" {
  enabled = false
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{
						"dhcp_enable0": "0", "dhcp_enable1": "0", "dhcp_enable2": "0", "dhcp_enable3": "0",
					})
					return nil
				},
			},
		},
	})
}

// The page's refusals of a pool.
func TestDHCPRefusals(t *testing.T) {
	r := dhcpRouter()
	r.Set(ipDistributionPage, "wan_br_enable", "1")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_dhcp" "this" { start_address = "10.23.1.0" }`,
				ExpectError: regexp.MustCompile(`last octet must be 1 to 254`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dhcp" "this" {
  start_address = "10.23.1.120"
  end_address   = "10.23.1.140"
}`,
				ExpectError: regexp.MustCompile(`Fios TV`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dhcp" "this" {
  start_address = "10.23.1.2"
  end_address   = "10.23.2.254"
}`,
				ExpectError: regexp.MustCompile(`more than 256`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dhcp" "this" {
  start_address = "10.23.0.1"
  end_address   = "10.23.0.50"
}`,
				ExpectError: regexp.MustCompile(`own address`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dhcp" "this" {
  start_address = "10.24.0.2"
  end_address   = "10.24.0.50"
}`,
				ExpectError: regexp.MustCompile(`outside the LAN`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_dhcp" "this" { enabled = true }`,
				ExpectError: regexp.MustCompile(`WAN bridge`),
			},
		},
	})
}
