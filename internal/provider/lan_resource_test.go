// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// lanRouter has the LAN keys of a CR1000B's cgi_net_connections.js, with
// homelab's router's LAN.
func lanRouter() *fakerouter.Router {
	r := fakerouter.New()
	connSet(r, connPage, map[string]string{
		"lan_ip": "10.23.0.1", "dhcp_ip": "10.23.0.1", "lan_mask0": "255.255.240.0", "dhcp_mask": "255.255.240.0",
		"dhcp_opt60_src_0_0": "10.23.0.100", "dhcp_opt60_dst_0_0": "10.23.0.150",
		"lan_ip1": "192.168.200.1", "lan_ip2": "192.168.150.1",
		"dhcp_start_ip": "10.23.1.2", "dhcp_end_ip": "10.23.1.254",
		"dhcp_enable0": "1", "dhcp_enable1": "1", "dhcp_enable2": "1", "dhcp_enable3": "1",
		"dhcp_mtu_enable": "0", "dhcp_mtu": "1500",
		"wan_br_enable": "0", "wan_disable": "0", "ip6eb_all": "1",
		"lan_br_ifname": "eth0_0 eth0_1 eth0_2 eth0_4", "wan_all_ifname": "eth1",
		"net_ifname": "eth0_0 eth0_1 eth0_2 eth0_4",
		"igmp_proxy": "", "igmp_mcast": "", "mld_proxy": "", "mld_snooping": "", "mld_mcast": "",
	})
	return r
}

func TestLANResource(t *testing.T) {
	r := lanRouter()
	seen := 0
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting the router's own settings writes nothing.
				Config: fakeConfig + `resource "cr1000_lan" "this" {
  ip_address  = "10.23.0.1"
  subnet_mask = "255.255.240.0"
  mtu_mode    = "automatic"
  bridge_mode = false
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_lan.this", "mtu"),
					connExpect(t, r, &seen),
				),
			},
			{
				// An MTU change alone is net_para 000.
				Config: fakeConfig + `resource "cr1000_lan" "this" {
  mtu_mode = "manual"
  mtu      = 1400
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_lan.this", "mtu", "1400"),
					connExpect(t, r, &seen, fakerouter.Form{
						Action: "ui_verizon_network_settings", Params: "000",
						Set: map[string]string{"dhcp_mtu": "1400", "dhcp_mtu_enable": "1"},
					}),
				),
			},
			{
				// A new address writes its DHCP copy; leaving manual mode
				// forgets the MTU.
				Config: fakeConfig + `resource "cr1000_lan" "this" {
  ip_address = "10.23.0.2"
  mtu_mode   = "automatic"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_lan.this", "mtu"),
					connExpect(t, r, &seen, fakerouter.Form{
						Action: "ui_verizon_network_settings", Params: "010",
						Set: map[string]string{"lan_ip": "10.23.0.2", "dhcp_ip": "10.23.0.2", "dhcp_mtu_enable": "0"},
					}),
				),
			},
			{
				// A new subnet moves the option 60 range with it.
				Config: fakeConfig + `resource "cr1000_lan" "this" {
  ip_address  = "10.24.0.1"
  subnet_mask = "255.255.255.0"
}`,
				Check: connExpect(t, r, &seen, fakerouter.Form{
					Action: "ui_verizon_network_settings", Params: "010",
					Set: map[string]string{
						"lan_ip": "10.24.0.1", "dhcp_ip": "10.24.0.1",
						"dhcp_opt60_src_0_0": "10.24.0.100", "dhcp_opt60_dst_0_0": "10.24.0.150",
						"lan_mask0": "255.255.255.0", "dhcp_mask": "255.255.255.0",
					},
				}),
			},
			{
				// Bridge mode on writes the page's bridge set.
				Config: fakeConfig + `resource "cr1000_lan" "this" {
  bridge_mode = true
}`,
				Check: connExpect(t, r, &seen, fakerouter.Form{
					Action: "ui_verizon_network_settings", Params: "111",
					Set: map[string]string{
						"wan_br_enable": "1", "wan_disable": "1", "ip6eb_all": "0",
						"net_ifname":   "eth0_0 eth0_1 eth0_2 eth0_4 eth1",
						"dhcp_enable0": "0", "dhcp_enable1": "0", "dhcp_enable2": "0", "dhcp_enable3": "0",
						"igmp_mcast": "eth1", "mld_snooping": "lan", "mld_mcast": "eth1",
					},
				}),
			},
			{
				// And off undoes it, leaving the DHCP server off.
				Config: fakeConfig + `resource "cr1000_lan" "this" {
  bridge_mode = false
}`,
				Check: connExpect(t, r, &seen, fakerouter.Form{
					Action: "ui_verizon_network_settings", Params: "110",
					Set: map[string]string{
						"wan_br_enable": "0", "wan_disable": "0", "ip6eb_all": "1",
						"net_ifname": "eth0_0 eth0_1 eth0_2 eth0_4",
						"igmp_proxy": "wan", "igmp_mcast": "wan", "mld_proxy": "wan6", "mld_mcast": "wan6",
					},
				}),
			},
			{
				ResourceName:      "cr1000_lan.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

// The page refuses an address in the DHCP pool, and checks the MTU's mode.
func TestLANResourceRefusals(t *testing.T) {
	r := lanRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_lan" "this" { ip_address = "10.23.1.20" }`,
				ExpectError: regexp.MustCompile(`DHCP pool`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_lan" "this" { ip_address = "192.168.200.1" }`,
				ExpectError: regexp.MustCompile(`router's pool`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_lan" "this" { mtu_mode = "manual" }`,
				ExpectError: regexp.MustCompile(`requires mtu`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_lan" "this" { mtu = 1400 }`,
				ExpectError: regexp.MustCompile(`only in manual mode`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_lan" "this" { subnet_mask = "255.255.255.254" }`,
				ExpectError: regexp.MustCompile(`subnet mask`),
			},
		},
	})
	if n := formCount(r); n != 0 {
		t.Errorf("the refusals sent %d forms", n)
	}
}
