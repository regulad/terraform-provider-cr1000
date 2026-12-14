// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// wanRouter has a CR1000B's WAN keys, on DHCP with automatic DNS as
// homelab's router is, with documentation addresses for its lease.
func wanRouter() *fakerouter.Router {
	r := fakerouter.New()
	connSet(r, connPage, map[string]string{
		"wan_mtu_enable": "0", "wan_mtu": "1500",
		"wan_proto": "dhcp", "wan_disable": "0", "wan_br_enable": "0",
		"wan_dhcp4_addr": "198.51.100.27", "wan_dhcp4_mask": "255.255.255.0", "wan_dhcp4_gateway": "198.51.100.1",
		"uci_wan_dhcp4_addr": "", "uci_wan_dhcp4_mask": "", "uci_wan_dhcp4_gateway": "",
		"wan_ip4over_enable": "0", "wan_ip4over_mask": "0.0.0.0",
		"wan_dns_enable": "1", "dns_auto_enable": "1", "wan_static_dns": "",
		"firewall_enable": "1", "firewall6_enable": "1",
		"ip6wan_DnsAuto": "1", "wan_ip6_dnslist": "0", "wan_ip6_auto_dnslist": "",
		"lan_ip": "10.23.0.1",
	})
	connSet(r, connMACPage, map[string]string{"macClone_enable": "0", "macClone_mac": ""})
	defer r.Lock()()
	r.ROD[connMACPage] = map[string]any{"szWanDefaultMAC": "02:00:00:00:00:01"}
	return r
}

func TestWANResource(t *testing.T) {
	r := wanRouter()
	seen := 0
	broad := func(params string, set map[string]string) fakerouter.Form {
		return fakerouter.Form{Action: "ui_verizon_broad_settings", Params: params, Set: set}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting the router's own settings writes nothing; the DHCP
				// lease isn't a setting.
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  mtu_mode                     = "automatic"
  ipv4_mode                    = "dhcp"
  subnet_mask_override_enabled = false
  dns_mode                     = "automatic"
  firewall_enabled             = true
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_wan.this", "ipv4_address"),
					resource.TestCheckNoResourceAttr("cr1000_wan.this", "dns_servers"),
					resource.TestCheckResourceAttr("cr1000_wan.this", "mac_address", "02:00:00:00:00:01"),
					connExpect(t, r, &seen),
				),
			},
			{
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  dns_mode    = "manual"
  dns_servers = ["192.0.2.53", "192.0.2.54"]
}`,
				Check: connExpect(t, r, &seen, broad("0,0,0,1", map[string]string{
					"dns_auto_enable": "0", "wan_static_dns": "192.0.2.53|192.0.2.54",
				})),
			},
			{
				// A static address writes both copies of each key; the lease's
				// mask is already the same.
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  ipv4_mode        = "static"
  ipv4_address     = "203.0.113.10"
  ipv4_subnet_mask = "255.255.255.0"
  ipv4_gateway     = "203.0.113.1"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_wan.this", "subnet_mask_override_enabled"),
					resource.TestCheckResourceAttr("cr1000_wan.this", "dns_servers.#", "2"),
					connExpect(t, r, &seen, broad("0,1,0,0", map[string]string{
						"wan_dhcp4_addr": "203.0.113.10", "uci_wan_dhcp4_addr": "203.0.113.10",
						"uci_wan_dhcp4_mask": "255.255.255.0",
						"wan_dhcp4_gateway":  "203.0.113.1", "uci_wan_dhcp4_gateway": "203.0.113.1",
						"wan_proto": "static",
					})),
				),
			},
			{
				// The firewall goes with its IPv6 twin; MAC Cloning is its own
				// write, in upper case.
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  firewall_enabled = false
  mac_address      = "02:ab:cd:ef:00:02"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wan.this", "mac_address", "02:ab:cd:ef:00:02"),
					connExpect(t, r, &seen,
						broad("0,0,1,0", map[string]string{"firewall_enable": "0", "firewall6_enable": "0"}),
						fakerouter.Form{Action: "ui_wan", Set: map[string]string{
							"macClone_enable": "1", "macClone_mac": "02:AB:CD:EF:00:02",
						}},
					),
				),
			},
			{
				// No IPv4 blanks the address keys and hands the IPv6 DNS list
				// over, as the page does.
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  ipv4_mode = "none"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_wan.this", "ipv4_address"),
					resource.TestCheckNoResourceAttr("cr1000_wan.this", "dns_mode"),
					connExpect(t, r, &seen, broad("0,1,0,0", map[string]string{
						"wan_disable":    "1",
						"wan_dhcp4_addr": "", "uci_wan_dhcp4_addr": "", "wan_dhcp4_mask": "", "uci_wan_dhcp4_mask": "",
						"wan_dhcp4_gateway": "", "uci_wan_dhcp4_gateway": "",
						"wan_ip6_auto_dnslist": "0",
					})),
				),
			},
			{
				// The factory MAC turns cloning off.
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  ipv4_mode                    = "dhcp"
  subnet_mask_override_enabled = true
  subnet_mask_override         = "255.255.0.0"
  dns_mode                     = "automatic"
  firewall_enabled             = true
  mac_address                  = "02:00:00:00:00:01"
}`,
				Check: connExpect(t, r, &seen,
					broad("0,1,1,1", map[string]string{
						"wan_disable": "0", "wan_ip4over_enable": "1", "wan_ip4over_mask": "255.255.0.0",
						"wan_proto": "dhcp", "dns_auto_enable": "1", "wan_static_dns": "", "wan_ip6_auto_dnslist": "",
						"firewall_enable": "1", "firewall6_enable": "1",
					}),
					fakerouter.Form{Action: "ui_wan", Set: map[string]string{"macClone_enable": "0", "macClone_mac": ""}},
				),
			},
			{
				// Turning the override off stores 0.0.0.0.
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  subnet_mask_override_enabled = false
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_wan.this", "subnet_mask_override"),
					connExpect(t, r, &seen, broad("0,1,0,0", map[string]string{
						"wan_ip4over_enable": "0", "wan_ip4over_mask": "0.0.0.0",
					})),
				),
			},
			{
				ResourceName:      "cr1000_wan.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

func TestWANResourceRefusals(t *testing.T) {
	r := wanRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_wan" "this" { ipv4_mode = "static" }`,
				ExpectError: regexp.MustCompile(`requires ipv4_address`),
			},
			{
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  ipv4_mode        = "static"
  ipv4_address     = "203.0.113.10"
  ipv4_subnet_mask = "255.255.255.0"
  ipv4_gateway     = "203.0.114.1"
}`,
				ExpectError: regexp.MustCompile(`one subnet`),
			},
			{
				Config: fakeConfig + `resource "cr1000_wan" "this" {
  dns_mode    = "manual"
  dns_servers = ["10.23.0.1"]
}`,
				ExpectError: regexp.MustCompile(`LAN address`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_wan" "this" { dns_mode = "manual" }`,
				ExpectError: regexp.MustCompile(`requires dns_servers`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_wan" "this" { mac_address = "02-00-00-00-00-01" }`,
				ExpectError: regexp.MustCompile(`hexadecimal`),
			},
		},
	})
	if n := formCount(r); n != 0 {
		t.Errorf("the refusals sent %d forms", n)
	}
}

// In bridge mode the WAN has no IPv4 settings to change.
func TestWANResourceBridged(t *testing.T) {
	r := wanRouter()
	r.Set(connPage, "wan_br_enable", "1")
	r.Set(connPage, "wan_disable", "1")
	seen := 0
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_wan" "this" { firewall_enabled = false }`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wan.this", "ipv4_mode", "none"),
					connExpect(t, r, &seen, fakerouter.Form{
						Action: "ui_verizon_broad_settings", Params: "0,0,1,0",
						Set: map[string]string{"firewall_enable": "0", "firewall6_enable": "0"},
					}),
				),
			},
			{
				Config:      fakeConfig + `resource "cr1000_wan" "this" { ipv4_mode = "dhcp" }`,
				ExpectError: regexp.MustCompile(`bridge mode is on`),
			},
		},
	})
}
