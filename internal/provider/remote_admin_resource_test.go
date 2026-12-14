// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// remoteAdminRouter serves cgi_ui_remote_admin.js as the CR1000B in the
// snapshot does; its redacted wan_ip4_ping and wan_ip6_ping are made up.
func remoteAdminRouter() *fakerouter.Router {
	r := fakerouter.New()
	for key, v := range map[string]string{
		"https_ipv4_enable":  "0",
		"https_ipv6_enable":  "0",
		"https_port":         "443",
		"remote_ipv4_enable": "0",
		"remote_ipv6_enable": "0",
		"wan_ip4_ping":       "1",
		"wan_ip4_traceroute": "1",
		"wan_ip6_ping":       "0",
		"wan_ip6_traceroute": "1",
	} {
		r.Set(remoteAdminPage, key, v)
	}
	return r
}

func TestRemoteAdminResource(t *testing.T) {
	r := remoteAdminRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing; the WAN answers
				// are stored inverted.
				Config: fakeConfig + `resource "cr1000_remote_admin" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_remote_admin.this", "https_ipv4", "false"),
					resource.TestCheckResourceAttr("cr1000_remote_admin.this", "wan_ipv4_icmp_echo", "false"),
					resource.TestCheckResourceAttr("cr1000_remote_admin.this", "wan_ipv6_icmp_echo", "true"),
					resource.TestCheckResourceAttr("cr1000_remote_admin.this", "wan_ipv6_udp_traceroute", "false"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// HTTPS is written with its twin key; the save has no action.
				Config: fakeConfig + `resource "cr1000_remote_admin" "this" {
  https_ipv6         = true
  wan_ipv4_icmp_echo = true
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_remote_admin.this", "https_ipv6", "true"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 1 {
							t.Errorf("the change sent %d forms", n)
						}
						f := lastForm(t, r)
						want := map[string]string{"https_ipv6_enable": "1", "remote_ipv6_enable": "1", "wan_ip4_ping": "0"}
						if f.Action != "" || f.Params != "" || !sameSet(f.Set, want) {
							t.Errorf("the save sent %+v, want %v", f, want)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_remote_admin.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

// Importing the snapshot's settings with them written out plans nothing.
func TestRemoteAdminImportSnapshot(t *testing.T) {
	r := remoteAdminRouter()
	config := fakeConfig + `resource "cr1000_remote_admin" "this" {
  https_ipv4              = false
  https_ipv6              = false
  wan_ipv4_icmp_echo      = false
  wan_ipv4_udp_traceroute = false
  wan_ipv6_icmp_echo      = true
  wan_ipv6_udp_traceroute = false
}`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps:                    importPlanSteps("cr1000_remote_admin.this", "cr1000", config),
	})
	if n := formCount(r); n != 0 {
		t.Errorf("importing sent %d forms", n)
	}
}
