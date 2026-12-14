// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// ipv6Router has a CR1000B's cgi_ipv6.js as homelab's router has it (IPv6 on,
// DHCPv6-PD, automatic DNS, stateless, subnet ID 00, RA lifetime 900 s), with
// a documentation prefix for the delegated one.
func ipv6Router() *fakerouter.Router {
	r := fakerouter.New()
	connSet(r, connIPv6Page, map[string]string{
		"ip6eb_all": "1", "ip6_disable_wan": "0", "ip6autoConfig": "0",
		"ip6wan_proto": "dhcpv6", "ip6wan_dhcpIapd": "1", "ip6wan_DnsAuto": "1", "ip6wan_staticDns": "",
		"ip6wan_UserdefinedWanPrefix": "0", "ip6wan_staticAddr": "0", "ip6wan_staticGw": "0", "ip6wan_staticPrefix": "0",
		"ip6delegatePrefix": "0", "ip6delegatePrefixLen": "0",
		"ip6lan0_mode": "1", "ip6lan0_prefix_changed": "",
		"ip6lan0_guaPrefix": "2001:db8:0:100::", "ip6lan0_guaPrefixLen": "64", "ip6lan0_guaAddr": "2001:db8:0:100::1",
		"ip6lan0_guaPrefix_static": "0", "ip6lan0_guaPrefixLen_static": "0", "ip6lan0_guaAddr_static": "fd00:0000::",
		"ip6d_lan0_poolS": "1000", "ip6d_lan0_poolE": "2000", "ip6d_lan0_vdLifetime": "3600",
		"ip6d_lan1_poolS": "", "ip6d_lan1_poolE": "", "ip6d_lan1_vdLifetime": "",
		"ip6lan_subid0": "00", "ip6lan_subid1": "", "ip6lan0_radvd_lifetime": "900",
		"ip6wantolan_ping": "1", "wan_br_enable": "0",
		"ipv6_wan_prefix": "2001:db8:0:100::", "ipv6_wan_prefix_len": "56",
	})
	return r
}

func TestIPv6Resource(t *testing.T) {
	r := ipv6Router()
	seen := 0
	form := func(action, params string, set map[string]string) fakerouter.Form {
		return fakerouter.Form{Action: action, Params: params, Set: set}
	}
	with := func(set map[string]string, k, v string) map[string]string {
		out := map[string]string{k: v}
		for key, val := range set {
			out[key] = val
		}
		return out
	}
	subnet := map[string]string{"ip6lan0_prefix_changed": "1", "ip6lan_subid0": "01", "ip6lan_subid1": "01"}
	autoconf := map[string]string{
		"ip6wan_proto": "autoconf", "ip6wan_staticDns": "2001:db8::53",
		"ip6lan0_guaPrefix_static": "2001:db8:3::", "ip6lan0_guaAddr_static": "2001:db8:3::1",
	}
	none := map[string]string{
		"ip6lan0_prefix_changed": "0", "ip6_disable_wan": "1",
		"ip6wan_proto": "disable", "ip6wan_DnsAuto": "1", "ip6wan_staticDns": "",
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting the router's own settings writes nothing.
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  enabled                               = true
  wan_mode                              = "dhcpv6_pd"
  dns_mode                              = "automatic"
  lan_mode                              = "stateless"
  subnet_id                             = "00"
  router_advertisement_lifetime_minutes = 15
  allow_wan_echo_requests               = false
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "lan_pool_start"),
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "lan_prefix"),
					resource.TestCheckResourceAttr("cr1000_ipv6.this", "delegated_prefix", "2001:db8:0:100::/56"),
					resource.TestCheckResourceAttr("cr1000_ipv6.this", "current_lan_prefix", "2001:db8:0:100::/64"),
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "dns_servers"),
					connExpect(t, r, &seen),
				),
			},
			{
				// A new subnet ID restarts IPv6 with R 1; the echo box adds the
				// ping request, which repeats the save's keys.
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  subnet_id               = "01"
  allow_wan_echo_requests = true
}`,
				Check: connExpect(t, r, &seen,
					form("ipv6_restart", "1", subnet),
					form("ui_ping6_wan2lan", "", with(subnet, "ip6wantolan_ping", "0")),
				),
			},
			{
				// DHCPv6-PD's DNS radio is a WAN change: R 0.
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  dns_mode    = "manual"
  dns_servers = ["2001:db8::53"]
}`,
				Check: connExpect(t, r, &seen, form("ipv6_restart", "0", map[string]string{
					"ip6lan0_prefix_changed": "0", "ip6wan_DnsAuto": "0", "ip6wan_staticDns": "2001:db8::53|",
				})),
			},
			{
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  lan_mode                     = "stateful"
  lan_pool_start               = "100"
  lan_pool_end                 = "1ff"
  lan_address_lifetime_minutes = 120
}`,
				Check: connExpect(t, r, &seen, form("ipv6_restart", "1", map[string]string{
					"ip6lan0_prefix_changed": "1", "ip6lan0_mode": "0",
					"ip6d_lan0_poolS": "100", "ip6d_lan0_poolE": "1ff", "ip6d_lan0_vdLifetime": "7200",
				})),
			},
			{
				// Static (Manually Configure) writes the WAN address's network
				// too.
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  wan_mode            = "static_manual"
  wan_assigned_prefix = ""
  wan_address         = "2001:db8:1::2/64"
  wan_gateway         = "2001:db8:1::1"
  lan_prefix          = "2001:db8:2::/64"
  lan_address         = "2001:db8:2::1"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "subnet_id"),
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "dns_mode"),
					resource.TestCheckResourceAttr("cr1000_ipv6.this", "dns_servers.0", "2001:db8::53"),
					connExpect(t, r, &seen, form("ipv6_restart", "0", map[string]string{
						"ip6wan_proto": "static", "ip6wan_UserdefinedWanPrefix": "",
						"ip6wan_staticAddr": "2001:db8:1::2/64", "ip6wan_staticPrefix": "2001:db8:1::/64",
						"ip6wan_staticGw":          "2001:db8:1::1",
						"ip6lan0_guaPrefix_static": "2001:db8:2::", "ip6lan0_guaPrefixLen_static": "64",
						"ip6lan0_guaAddr_static": "2001:db8:2::1",
					})),
				),
			},
			{
				// Static (Auto-Configure) from another mode is two requests,
				// and writes a single DNS server alone.
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  wan_mode    = "static_auto"
  lan_prefix  = "2001:db8:3::/64"
  lan_address = "2001:db8:3::1"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "wan_address"),
					connExpect(t, r, &seen,
						form("wan_ipv6_auto_conf", "modechange", autoconf),
						form("ipv6_restart", "0", autoconf),
					),
				),
			},
			{
				// None is wan_ipv6_none, then ipv6_addrclear.
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  wan_mode = "none"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "lan_prefix"),
					resource.TestCheckNoResourceAttr("cr1000_ipv6.this", "dns_servers"),
					connExpect(t, r, &seen,
						form("wan_ipv6_none", "0", none),
						form("ipv6_addrclear", "", none),
					),
				),
			},
			{
				// Off is ipv6_disable, 1 for WAN mode None.
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  enabled                 = false
  allow_wan_echo_requests = false
}`,
				Check: connExpect(t, r, &seen,
					form("ipv6_disable", "1", map[string]string{"ip6eb_all": "0"}),
					form("ui_ping6_wan2lan", "", map[string]string{"ip6eb_all": "0", "ip6wantolan_ping": "1"}),
				),
			},
			{
				ResourceName:      "cr1000_ipv6.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

func TestIPv6ResourceRefusals(t *testing.T) {
	r := ipv6Router()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_ipv6" "this" { subnet_id = "fb" }`,
				ExpectError: regexp.MustCompile(`up to fa`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_ipv6" "this" { wan_mode = "static_manual" }`,
				ExpectError: regexp.MustCompile(`requires wan_address`),
			},
			{
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  wan_mode    = "static_auto"
  lan_prefix  = "2001:db8:3::/72"
  lan_address = "2001:db8:3::1"
}`,
				ExpectError: regexp.MustCompile(`16 to 64`),
			},
			{
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  wan_mode    = "static_auto"
  lan_prefix  = "2001:db8:3::/64"
  lan_address = "2001:db8:4::1"
}`,
				ExpectError: regexp.MustCompile(`must begin`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_ipv6" "this" { lan_mode = "stateful" }`,
				ExpectError: regexp.MustCompile(`requires lan_pool_start`),
			},
			{
				Config: fakeConfig + `resource "cr1000_ipv6" "this" {
  lan_mode                     = "stateful"
  lan_pool_start               = "fff"
  lan_pool_end                 = "100"
  lan_address_lifetime_minutes = 60
}`,
				ExpectError: regexp.MustCompile(`above its end`),
			},
			{
				// Only the echo box changes while IPv6 is off.
				PreConfig:   func() { r.Set(connIPv6Page, "ip6eb_all", "0") },
				Config:      fakeConfig + `resource "cr1000_ipv6" "this" { router_advertisement_lifetime_minutes = 30 }`,
				ExpectError: regexp.MustCompile(`IPv6 is off`),
			},
			{
				PreConfig: func() {
					r.Set(connIPv6Page, "ip6eb_all", "1")
					r.Set(connIPv6Page, "ip6wan_proto", "autoconf")
					r.Set(connIPv6Page, "ip6autoConfig", "1")
				},
				Config:      fakeConfig + `resource "cr1000_ipv6" "this" { wan_mode = "dhcpv6_pd" }`,
				ExpectError: regexp.MustCompile(`auto-configuring`),
			},
		},
	})
	if n := formCount(r); n != 0 {
		t.Errorf("the refusals sent %d forms", n)
	}
}

// The prefixes the router reports read as addr/len with the host bits
// cleared, and as null when it reports none.
func TestIPv6StatusPrefix(t *testing.T) {
	for _, c := range []struct{ addr, length, want string }{
		{"2001:db8:0:1a5::", "64", "2001:db8:0:1a5::/64"},
		{"2001:db8:0:1a5::1", "56", "2001:db8:0:100::/56"},
		{"", "64", ""},
		{"0", "0", ""},
		{"::", "64", ""},
		{"not an address", "64", ""},
	} {
		p := pages{connIPv6Page: &client.Page{Cfg: map[string]client.Cfg{
			"a": {Value: c.addr}, "n": {Value: c.length},
		}}}
		got := ipv6StatusPrefix(p, "a", "n")
		if c.want == "" && !got.IsNull() || c.want != "" && got.ValueString() != c.want {
			t.Errorf("ipv6StatusPrefix(%q, %q) = %v, want %q", c.addr, c.length, got, c.want)
		}
	}
}
