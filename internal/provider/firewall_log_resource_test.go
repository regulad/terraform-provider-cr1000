// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// firewallLogSnapshot is cgi_log.js's boxes as the CR1000B's snapshot has
// them.
var firewallLogSnapshot = map[string]string{
	"log_in": "0", "log_out": "0", "log_all": "0", "log_winnuke": "1", "log_mcast_bcast": "1",
	"log_echo_chargen": "1", "log_defrag_error": "1", "log_icmp_redirect": "1", "log_icmp_mcst": "1",
	"log_block_frag": "1", "log_illegal_packet": "1", "log_icmp_flood": "1", "log_syn": "1",
	"log_udp_flood": "1", "log_remote_admin": "0", "log_conn_state": "0",
}

func firewallLogRouter() *fakerouter.Router {
	r := fakerouter.New()
	for k, v := range firewallLogSnapshot {
		r.Set(firewallLogPage, k, v)
	}
	return r
}

func TestFirewallLogResource(t *testing.T) {
	r := firewallLogRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_firewall_log" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_firewall_log.this", "accepted_incoming", "false"),
					resource.TestCheckResourceAttr("cr1000_firewall_log.this", "blocked_syn_flood", "true"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				Config: fakeConfig + `resource "cr1000_firewall_log" "this" {
  blocked_all       = true
  connection_states = true
  blocked_winnuke   = true
}`,
				Check: func(*tfstate.State) error {
					f := lastForm(t, r)
					if f.Action != "" || len(f.Set) != 2 || f.Set["log_all"] != "1" || f.Set["log_conn_state"] != "1" {
						t.Errorf("the save sent %+v", f)
					}
					return nil
				},
			},
			{
				ResourceName:      "cr1000_firewall_log.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

func TestFirewallLogResourceSnapshotImport(t *testing.T) {
	r := firewallLogRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config: fwImportConfig + `resource "cr1000_firewall_log" "this" {
  accepted_incoming              = false
  accepted_outgoing              = false
  blocked_all                    = false
  blocked_winnuke                = true
  blocked_multicast_broadcast    = true
  blocked_echo_chargen           = true
  blocked_defragmentation_error  = true
  blocked_icmp_redirect          = true
  blocked_icmp_multicast         = true
  blocked_fragments              = true
  blocked_illegal_options        = true
  blocked_icmp_flood             = true
  blocked_syn_flood              = true
  blocked_udp_flood              = true
  remote_administration_attempts = false
  connection_states              = false
}`,
			ResourceName:    "cr1000_firewall_log.this",
			ImportState:     true,
			ImportStateKind: resource.ImportBlockWithID,
			ImportStateId:   "cr1000",
		}},
	})
}
