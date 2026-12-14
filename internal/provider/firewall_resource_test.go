// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// firewallRouter serves the General and SIP ALG pages as the CR1000B's
// snapshot has them.
func firewallRouter() *fakerouter.Router {
	r := fakerouter.New()
	r.Set(firewallGeneralPage, "firewall_ipv4_level", "1")
	r.Set(firewallGeneralPage, "firewall_ipv6_level", "1")
	r.Set(firewallGeneralPage, "firewall_allow_stb", "0")
	r.Set(firewallGeneralPage, "ip6eb_all", "1")
	r.Set(firewallSIPALGPage, "firewall_sip_enable", "0")
	return r
}

// fwImportConfig is fakeConfig for a plannable import step, which gets no
// required_providers block of terraform-plugin-testing's own.
const fwImportConfig = `
terraform {
  required_providers {
    cr1000 = { source = "registry.opentofu.org/regulad/cr1000" }
  }
}
` + fakeConfig

// firewallSnapshotConfig is the snapshot's settings, written out.
const firewallSnapshotConfig = `resource "cr1000_firewall" "this" {
  ipv4_security_level          = "normal"
  ipv6_security_level          = "normal"
  outbound_set_top_box_traffic = false
  sip_alg                      = false
}`

func TestFirewallResource(t *testing.T) {
	r := firewallRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing.
				Config: fakeConfig + `resource "cr1000_firewall" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_firewall.this", "ipv4_security_level", "normal"),
					resource.TestCheckResourceAttr("cr1000_firewall.this", "ipv6_security_level", "normal"),
					resource.TestCheckResourceAttr("cr1000_firewall.this", "outbound_set_top_box_traffic", "false"),
					resource.TestCheckResourceAttr("cr1000_firewall.this", "sip_alg", "false"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// Each page's save is its own form, with no action.
				Config: fakeConfig + `resource "cr1000_firewall" "this" {
  ipv4_security_level = "high"
  sip_alg             = true
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_firewall.this", "ipv4_security_level", "high"),
					func(*tfstate.State) error {
						defer r.Lock()()
						if len(r.Forms) != 2 {
							t.Fatalf("the change sent %d forms", len(r.Forms))
						}
						general, sip := r.Forms[0], r.Forms[1]
						if general.Action != "" || len(general.Set) != 1 || general.Set["firewall_ipv4_level"] != "2" {
							t.Errorf("the General save sent %+v", general)
						}
						if sip.Action != "" || len(sip.Set) != 1 || sip.Set["firewall_sip_enable"] != "1" {
							t.Errorf("the SIP ALG save sent %+v", sip)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_firewall.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

// Importing the snapshot's settings, written out, plans nothing.
func TestFirewallResourceSnapshotImport(t *testing.T) {
	r := firewallRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config:          fwImportConfig + firewallSnapshotConfig,
			ResourceName:    "cr1000_firewall.this",
			ImportState:     true,
			ImportStateKind: resource.ImportBlockWithID,
			ImportStateId:   "cr1000",
		}},
	})
}
