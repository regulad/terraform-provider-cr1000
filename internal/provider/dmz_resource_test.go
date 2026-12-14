// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// dmzRouter serves the DMZ Host page as the CR1000B's snapshot has it: both
// DMZs off, without hosts.
func dmzRouter() *fakerouter.Router {
	r := fakerouter.New()
	r.Set(dmzPage, "firewall_dmz_enable", "0")
	r.Set(dmzPage, "firewall_dmz_ip", "")
	r.Set(dmzPage, "firewall_dmz6_enable", "0")
	r.Set(dmzPage, "firewall_dmz6_mac", "")
	r.Set(dmzPage, "ip6eb_all", "1")
	r.Set(dmzPage, "lan_ip", "10.23.0.1")
	r.Set(dmzPage, "lan_mask", "255.255.240.0")
	return r
}

func TestDMZResource(t *testing.T) {
	r := dmzRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_dmz" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_dmz.this", "ipv4_enabled", "false"),
					resource.TestCheckNoResourceAttr("cr1000_dmz.this", "ipv4_host"),
					resource.TestCheckResourceAttr("cr1000_dmz.this", "ipv6_enabled", "false"),
					resource.TestCheckNoResourceAttr("cr1000_dmz.this", "ipv6_host_mac"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				Config: fakeConfig + `resource "cr1000_dmz" "this" {
  ipv4_enabled  = true
  ipv4_host     = "10.23.2.40"
  ipv6_enabled  = true
  ipv6_host_mac = "aa:bb:cc:dd:ee:ff"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_dmz.this", "ipv4_host", "10.23.2.40"),
					func(*tfstate.State) error {
						f := lastForm(t, r)
						if f.Action != "ui_firewall" || len(f.Set) != 4 || f.Set["firewall_dmz_enable"] != "1" ||
							f.Set["firewall_dmz_ip"] != "10.23.2.40" || f.Set["firewall_dmz6_enable"] != "1" ||
							f.Set["firewall_dmz6_mac"] != "aa:bb:cc:dd:ee:ff" {
							t.Errorf("the save sent %+v", f)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_dmz.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// Off clears the host, as the page does.
				Config: fakeConfig + `resource "cr1000_dmz" "this" {
  ipv4_enabled = false
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckNoResourceAttr("cr1000_dmz.this", "ipv4_host"),
					resource.TestCheckResourceAttr("cr1000_dmz.this", "ipv6_enabled", "true"),
					func(*tfstate.State) error {
						f := lastForm(t, r)
						if f.Action != "ui_firewall" || len(f.Set) != 2 || f.Set["firewall_dmz_enable"] != "0" || f.Set["firewall_dmz_ip"] != "" {
							t.Errorf("the save sent %+v", f)
						}
						return nil
					},
				),
			},
		},
	})
}

// The page's checks of an IPv4 host against the LAN.
func TestDMZResourceRefusesHost(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"10.23.0.1", "router's own address"},
		{"10.24.0.5", "not in the router's LAN subnet"},
		{"10.23.0.0", "network address"},
		{"10.23.15.255", "broadcast address"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			r := dmzRouter()
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: withFakeRouter(t, r),
				Steps: []resource.TestStep{{
					Config: fakeConfig + `resource "cr1000_dmz" "this" {
  ipv4_enabled = true
  ipv4_host    = "` + tc.host + `"
}`,
					ExpectError: regexp.MustCompile(tc.want),
				}},
			})
		})
	}
}

// A host is set only with its DMZ on, and a DMZ on needs its host.
func TestDMZResourceValidation(t *testing.T) {
	r := dmzRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_dmz" "this" { ipv4_host = "10.23.2.40" }`,
				ExpectError: regexp.MustCompile(`A DMZ host needs its DMZ on`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_dmz" "this" { ipv6_enabled = true }`,
				ExpectError: regexp.MustCompile(`A DMZ needs its host`),
			},
		},
	})
}

func TestDMZResourceSnapshotImport(t *testing.T) {
	r := dmzRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config: fwImportConfig + `resource "cr1000_dmz" "this" {
  ipv4_enabled = false
  ipv6_enabled = false
}`,
			ResourceName:    "cr1000_dmz.this",
			ImportState:     true,
			ImportStateKind: resource.ImportBlockWithID,
			ImportStateId:   "cr1000",
		}},
	})
}
