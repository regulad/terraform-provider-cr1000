// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"maps"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// dnsRouter is a router whose cgi_dns_server.js holds what the CR1000B's
// does: every slot, two IPv4 records and rebind protection off.
func dnsRouter() *fakerouter.Router {
	r := fakerouter.New()
	for n := range dnsSlots {
		for _, k := range []string{"dns_ip", "dns_name", "dns_ipv6_ip", "dns_ipv6_name"} {
			r.Set(dnsServerPage, slotKey(k, n), "")
		}
	}
	for n := 0; n <= rebindSlots; n++ {
		r.Set(dnsServerPage, slotKey("pass_ip", n), "")
		r.Set(dnsServerPage, slotKey("pass_sub", n), "")
	}
	r.Set(dnsServerPage, "stop_rebind_enable", "0")
	r.Set(dnsServerPage, "lan_ip", "10.23.0.1")
	r.Set(dnsServerPage, "lan_mask", "255.255.240.0")
	r.Set(dnsServerPage, "dns_ip0", "10.23.2.32")
	r.Set(dnsServerPage, "dns_name0", "freeipa")
	r.Set(dnsServerPage, "dns_ip1", "10.23.2.32")
	r.Set(dnsServerPage, "dns_name1", "freeipa.example.internal")
	r.Set(dnsServerPage, "pass_ip0", "127.0.0.0")
	r.Set(dnsServerPage, "pass_sub0", "8")
	defer r.Lock()()
	r.ROD[dnsServerPage] = map[string]any{
		"get_dhcp_hosts":     [][]string{{"laptop", "10.23.1.5"}},
		"get_ipv6_ndp_hosts": [][]string{},
	}
	return r
}

// lastForms returns the fake router's last n forms.
func lastForms(t *testing.T, r *fakerouter.Router, n int) []fakerouter.Form {
	t.Helper()
	defer r.Lock()()
	if len(r.Forms) < n {
		t.Fatalf("%d forms were sent, not %d", len(r.Forms), n)
	}
	return r.Forms[len(r.Forms)-n:]
}

func checkForm(t *testing.T, f fakerouter.Form, action, params string, set map[string]string) {
	t.Helper()
	if f.Action != action || f.Params != params {
		t.Errorf("the save sent action %q, params %q; want %q, %q", f.Action, f.Params, action, params)
	}
	if !maps.Equal(f.Set, set) {
		t.Errorf("the save set %v; want %v", f.Set, set)
	}
}

const dnsAdopted = `resource "cr1000_dns" "this" {
  records = [
    { host_name = "freeipa", address = "10.23.2.32" },
    { host_name = "freeipa.example.internal", address = "10.23.2.32" },
  ]
  rebind_protection = false
  rebind_exceptions = ["127.0.0.0/8"]
}`

func TestDNSResource(t *testing.T) {
	r := dnsRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// The router's configuration, written out, writes nothing.
				Config: fakeConfig + dnsAdopted,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_dns.this", "records.#", "2"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_dns.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// A changed address is rewritten in its slot, a new record
				// takes its family's first free slot, and the rebind settings
				// are saved apart, as the page's Apply Changes does.
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records = [
    { host_name = "freeipa", address = "10.23.2.33" },
    { host_name = "freeipa.example.internal", address = "10.23.2.32" },
    { host_name = "nas", address = "fd83:b84c:aa57:1::5" },
  ]
  rebind_protection = true
  rebind_exceptions = ["127.0.0.0/8", "10.0.0.0/8", "192.168.50.0/24"]
}`,
				Check: func(*tfstate.State) error {
					fs := lastForms(t, r, 2)
					checkForm(t, fs[0], "dnsmasq_reload", "", map[string]string{
						"dns_ip0": "10.23.2.33", "dns_ipv6_ip0": "fd83:b84c:aa57:1::5", "dns_ipv6_name0": "nas",
					})
					checkForm(t, fs[1], "dnsmasq_restart", "", map[string]string{
						"stop_rebind_enable": "1", "pass_ip1": "10.0.0.0", "pass_sub1": "8",
						"pass_ip4": "192.168.50.0", "pass_sub4": "24",
					})
					return nil
				},
			},
			{
				// A removed record's slot is blanked, not renumbered.
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records = [
    { host_name = "freeipa.example.internal", address = "10.23.2.32" },
    { host_name = "nas", address = "fd83:b84c:aa57:1::5" },
  ]
  rebind_protection = true
  rebind_exceptions = ["127.0.0.0/8", "10.0.0.0/8", "192.168.50.0/24"]
}`,
				Check: func(*tfstate.State) error {
					checkForm(t, lastForm(t, r), "dnsmasq_reload", "", map[string]string{"dns_ip0": "", "dns_name0": ""})
					if v := r.Get(dnsServerPage, "dns_name1"); v != "freeipa.example.internal" {
						t.Errorf("slot 1 holds %q", v)
					}
					return nil
				},
			},
			{
				// None: every slot is blank.
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records           = []
  rebind_exceptions = []
}`,
				Check: func(*tfstate.State) error {
					fs := lastForms(t, r, 2)
					checkForm(t, fs[0], "dnsmasq_reload", "", map[string]string{
						"dns_ip1": "", "dns_name1": "", "dns_ipv6_ip0": "", "dns_ipv6_name0": "",
					})
					checkForm(t, fs[1], "dnsmasq_restart", "", map[string]string{
						"pass_ip0": "", "pass_sub0": "", "pass_ip1": "", "pass_sub1": "", "pass_ip4": "", "pass_sub4": "",
					})
					return nil
				},
			},
		},
	})
}

// The page's refusals: IPv4 names unique and well formed, no DHCP client's
// name, at most six custom exceptions, ranges inside the private ones.
func TestDNSRefusals(t *testing.T) {
	r := dnsRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records = [
    { host_name = "a", address = "10.23.2.1" },
  ]
  rebind_exceptions = []
}`,
				ExpectError: regexp.MustCompile(`at least 2 characters`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records = [
    { host_name = "nas", address = "10.23.2.1" },
    { host_name = "nas", address = "10.23.2.2" },
  ]
  rebind_exceptions = []
}`,
				ExpectError: regexp.MustCompile(`names two IPv4 records`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records           = [{ host_name = "nas", address = "fd83::0:5" }]
  rebind_exceptions = []
}`,
				ExpectError: regexp.MustCompile(`canonical form`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records           = []
  rebind_exceptions = ["8.8.8.0/24"]
}`,
				ExpectError: regexp.MustCompile(`outside 127.0.0.0/8`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records = []
  rebind_exceptions = [
    "10.1.0.0/16", "10.2.0.0/16", "10.3.0.0/16", "10.4.0.0/16",
    "10.5.0.0/16", "10.6.0.0/16", "10.7.0.0/16",
  ]
}`,
				ExpectError: regexp.MustCompile(`can't exceed 6`),
			},
			{
				Config: fakeConfig + `resource "cr1000_dns" "this" {
  records           = [{ host_name = "laptop", address = "10.23.2.9" }]
  rebind_exceptions = []
}`,
				ExpectError: regexp.MustCompile(`DHCP client`),
			},
		},
	})
}
