// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// upnpRouter serves the UPnP page as the CR1000B's snapshot has it.
func upnpRouter() *fakerouter.Router {
	r := fakerouter.New()
	r.Set(upnpPage, "upnp_enable", "1")
	r.Set(upnpPage, "upnp_autoclean", "1")
	return r
}

func TestUPnPResource(t *testing.T) {
	r := upnpRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_upnp" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_upnp.this", "enabled", "true"),
					resource.TestCheckResourceAttr("cr1000_upnp.this", "automatic_cleanup", "true"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// Off, with the cleanup left on: the boxes are independent.
				Config: fakeConfig + `resource "cr1000_upnp" "this" {
  enabled           = false
  automatic_cleanup = true
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_upnp.this", "enabled", "false"),
					func(*tfstate.State) error {
						f := lastForm(t, r)
						if f.Action != "ui_upnp" || f.Params != "" || len(f.Set) != 1 || f.Set["upnp_enable"] != "0" {
							t.Errorf("the save sent %+v", f)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_upnp.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

func TestUPnPResourceSnapshotImport(t *testing.T) {
	r := upnpRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{{
			Config: fwImportConfig + `resource "cr1000_upnp" "this" {
  enabled           = true
  automatic_cleanup = true
}`,
			ResourceName:    "cr1000_upnp.this",
			ImportState:     true,
			ImportStateKind: resource.ImportBlockWithID,
			ImportStateId:   "cr1000",
		}},
	})
}
