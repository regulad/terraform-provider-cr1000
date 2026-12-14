// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// ddnsRouter is a router whose cgi_dynamic_dns.js holds ten empty slots, as
// the CR1000B's does, with unusedPassword in each slot's password: whether
// the router keeps one there is unknown.
func ddnsRouter(unusedPassword string) *fakerouter.Router {
	r := fakerouter.New()
	for n := range ddnsSlots {
		for _, f := range ddnsFields {
			r.Set(dynamicDNSPage, slotKey(f, n), "")
		}
		r.Set(dynamicDNSPage, ddnsKey("enable", n), "0")
		r.Set(dynamicDNSPage, ddnsKey("ssl", n), "0")
		r.Set(dynamicDNSPage, ddnsKey("password", n), unusedPassword)
	}
	defer r.Lock()()
	r.ROD[dynamicDNSPage] = map[string]any{"rt_wan": "ETHWAN", "wanIPAddress": "192.0.2.1"}
	return r
}

func TestDynamicDNSResource(t *testing.T) {
	for _, unused := range []string{"", "made-up-unused"} {
		t.Run("unused password "+map[bool]string{true: "empty", false: "set"}[unused == ""], func(t *testing.T) {
			testDynamicDNS(t, unused)
		})
	}
}

func testDynamicDNS(t *testing.T, unused string) {
	r := ddnsRouter(unused)
	const two = `resource "cr1000_dynamic_dns" "this" {
  entries = {
    "a.example.com" = {
      service             = "dyndns"
      user_name           = "alice"
      password_wo         = "made-up-a"
      password_wo_version = 1
    }
    "b.example.com" = {
      service   = "noip"
      user_name = "bob"
      ssl       = false
    }
  }
}`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// No entries, as the router has: nothing is written.
				Config: fakeConfig + `resource "cr1000_dynamic_dns" "this" {
  entries = {}
}`,
				Check: func(*tfstate.State) error {
					if n := formCount(r); n != 0 {
						t.Errorf("adopting sent %d forms", n)
					}
					return nil
				},
			},
			{
				ResourceName:      "cr1000_dynamic_dns.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// Adds take the first slots, in one save with no action.
				Config: fakeConfig + two,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_dynamic_dns.this", "entries.%", "2"),
					resource.TestCheckNoResourceAttr("cr1000_dynamic_dns.this", "entries.a.example.com.password_wo"),
					func(*tfstate.State) error {
						want := map[string]string{
							"ddns_enable0": "1", "ddns_ssl0": "1", "ddns_hostname0": "a.example.com",
							"ddns_username0": "alice", "ddns_password0": "made-up-a", "ddns_service0": "dyn.com",
							"ddns_enable1": "1", "ddns_hostname1": "b.example.com", "ddns_username1": "bob",
							"ddns_service1": "no-ip.com",
						}
						if unused != "" {
							want["ddns_password1"] = ""
						}
						checkForm(t, lastForm(t, r), "", "", want)
						return nil
					},
				),
			},
			{
				ResourceName:            "cr1000_dynamic_dns.this",
				ImportState:             true,
				ImportStateId:           "cr1000",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"entries.a.example.com.password_wo_version"},
			},
			{
				// A new password without a new version isn't written; with
				// one, only the password is.
				Config: fakeConfig + `resource "cr1000_dynamic_dns" "this" {
  entries = {
    "a.example.com" = {
      service             = "dyndns"
      user_name           = "alice"
      password_wo         = "made-up-a2"
      password_wo_version = 2
    }
    "b.example.com" = {
      service   = "noip"
      user_name = "bob"
      ssl       = false
    }
  }
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{"ddns_password0": "made-up-a2"})
					return nil
				},
			},
			{
				// Removing the first entry shifts the second into its slot,
				// password included, and blanks the slot it leaves.
				Config: fakeConfig + `resource "cr1000_dynamic_dns" "this" {
  entries = {
    "b.example.com" = {
      service   = "noip"
      user_name = "bob"
      ssl       = false
    }
  }
}`,
				Check: func(*tfstate.State) error {
					want := map[string]string{
						"ddns_ssl0": "0", "ddns_hostname0": "b.example.com", "ddns_username0": "bob",
						"ddns_password0": "", "ddns_service0": "no-ip.com",
						"ddns_enable1": "0", "ddns_ssl1": "", "ddns_hostname1": "", "ddns_username1": "", "ddns_service1": "",
					}
					checkForm(t, lastForm(t, r), "", "", want)
					return nil
				},
			},
			{
				// An edit rewrites its slot, keeping ddns_enable.
				Config: fakeConfig + `resource "cr1000_dynamic_dns" "this" {
  entries = {
    "b.example.com" = {
      service   = "easydns"
      user_name = "bob"
      ssl       = false
    }
  }
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{"ddns_service0": "easydns.com"})
					return nil
				},
			},
			{
				Config: fakeConfig + `resource "cr1000_dynamic_dns" "this" {
  entries = {}
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "", "", map[string]string{
						"ddns_enable0": "0", "ddns_ssl0": "", "ddns_hostname0": "", "ddns_username0": "", "ddns_service0": "",
					})
					return nil
				},
			},
		},
	})
}
