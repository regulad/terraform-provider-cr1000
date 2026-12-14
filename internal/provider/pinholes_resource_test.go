// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"
)

const pinholeAdopted = `resource "cr1000_pinholes" "this" {
  rules = [
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0010", protocol = "tcp", ports = ["8080"] },
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0011", protocol = "both", ports = ["443"] },
  ]
}`

func pinholeFake() *rulesFake {
	return rulesTableFake("pinholerule", []map[string]any{
		{"id": 6, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0010", "port_rule_id": 47, "schedule_rule_id": 0},
		{"id": 7, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0011", "port_rule_id": 50, "schedule_rule_id": 0},
	},
		map[string]any{"id": 47, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(49, 1, 0, "", 1, "8080", "")}},
		map[string]any{"id": 50, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(52, 8, 0, "", 1, "443", "")}},
	)
}

func TestPinholesResource(t *testing.T) {
	f := pinholeFake()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, f.r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + pinholeAdopted,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_pinholes.this", "rules.#", "2"),
					func(*tfstate.State) error {
						if n := rulesDBCount(f.r); n != 0 {
							t.Errorf("adopting sent %d requests", n)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_pinholes.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// The first changes in place, its address written compressed;
				// the second moves to a service, so it is deleted and created;
				// a third comes.
				Config: fakeConfig + `resource "cr1000_pinholes" "this" {
  rules = [
    { internal_address = "2001:db8::10", external_host = "2001:db8:1::1", protocol = "tcp", ports = ["8080"] },
    { internal_address = "2001:db8::11", external_host = "example.com", service = "Pelican", schedule = "Night" },
    { internal_address = "2001:db8::12", protocol = "udp", ports = ["2000-2001", "1337"] },
  ]
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckTypeSetElemNestedAttrs("cr1000_pinholes.this", "rules.*", map[string]string{
						"internal_address": "2001:db8::10", "external_host": "2001:db8:1::1",
					}),
					func(*tfstate.State) error {
						body := rulesLastEdit(t, f, "pinholerule")
						want := []string{
							`{"enable":"1","port_rule_id":21,"privateIP":"2001:db8::11","publicDomain":"example.com","publicIP":"","schedule_rule_id":7,"type":"create"}`,
							`{"enable":"1","ports":[{"dest_port":"1337","dest_type":1,"source_port":"","source_type":0,"type":2},` +
								`{"dest_port":"2000:2001","dest_type":2,"source_port":"","source_type":0,"type":2}],` +
								`"privateIP":"2001:db8::12","publicDomain":"","publicIP":"-1","schedule_rule_id":0,"type":"create"}`,
							`{"enable":"1","id":6,"port_rule_id":47,"ports":[{"dest_port":"8080","dest_type":1,"source_port":"","source_type":0,"type":1}],` +
								`"privateIP":"2001:db8::10","publicDomain":"","publicIP":"2001:db8:1::1","schedule_rule_id":0,"type":"update"}`,
							`{"id":7,"port_rule_id":"443","type":"delete"}`,
						}
						if len(body) != len(want) {
							t.Fatalf("the batch is %v", rulesJSON(body))
						}
						for i := range want {
							if got := rulesJSON(body[i]); got != want[i] {
								t.Errorf("element %d is\n%s\nwant\n%s", i, got, want[i])
							}
						}
						return nil
					},
				),
			},
			{
				Config: fakeConfig + `resource "cr1000_pinholes" "this" {
  rules = []
}`,
				Check: func(*tfstate.State) error {
					defer f.r.Lock()()
					if n := len(f.r.Tables["pinholerule"]); n != 0 {
						t.Errorf("%d pinholes remain", n)
					}
					return nil
				},
			},
		},
	})
}

func TestPinholesResourceValidation(t *testing.T) {
	f := pinholeFake()
	cases := []struct{ rules, want string }{
		{`{ internal_address = "192.168.1.2", protocol = "tcp", ports = ["80"] }`, `IPv6\s+address`},
		{`{ internal_address = "2001:db8::1", protocol = "tcp" }`, `needs\s+ports`},
		{`{ internal_address = "2001:db8::1", service = "HTTP", ports = ["80"] }`, `takes\s+no\s+ports`},
		{`{ internal_address = "2001:db8::1", protocol = "gre", ports = ["80"] }`, `value\s+must\s+be\s+one\s+of`},
		{`{ internal_address = "2001:db8::1", external_host = "a b", protocol = "tcp", ports = ["80"] }`, `neither\s+an\s+IPv6`},
	}
	var steps []resource.TestStep
	for _, c := range cases {
		steps = append(steps, resource.TestStep{
			Config:      fakeConfig + "resource \"cr1000_pinholes\" \"this\" {\n  rules = [\n    " + c.rules + "\n  ]\n}",
			ExpectError: regexp.MustCompile(c.want),
			PlanOnly:    true,
		})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: withFakeRouter(t, f.r), Steps: steps})
}

// A pinhole named relative to the delegated prefix adopts as such, keeps no
// address in state, follows a rotation, and a literal in the prefix is
// refused.
func TestPinholesRelative(t *testing.T) {
	f := rulesTableFake("pinholerule", []map[string]any{
		{"id": 6, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:db8:0:100:be24:11ff:fe0b:769e", "port_rule_id": 47, "schedule_rule_id": 0},
	},
		map[string]any{"id": 47, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(49, 1, 0, "", 1, "2022", "")}},
	)
	f.r.Set(connIPv6Page, "ipv6_wan_prefix", "2001:db8:0:100::")
	relative := fakeConfig + `resource "cr1000_pinholes" "this" {
  rules = [
    { internal_subnet_id = "00", internal_interface_id = "be24:11ff:fe0b:769e", protocol = "tcp", ports = ["2022"] },
  ]
}`
	noAddress := func(s *tfstate.State) error {
		for k, v := range s.RootModule().Resources["cr1000_pinholes.this"].Primary.Attributes {
			if strings.Contains(v, "2001:db8:0:") {
				t.Errorf("state holds an address: %s = %s", k, v)
			}
		}
		return nil
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, f.r),
		Steps: []resource.TestStep{
			{
				Config: relative,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckTypeSetElemNestedAttrs("cr1000_pinholes.this", "rules.*", map[string]string{
						"internal_subnet_id": "00", "internal_interface_id": "be24:11ff:fe0b:769e",
					}),
					noAddress,
					func(*tfstate.State) error {
						if n := rulesDBCount(f.r); n != 0 {
							t.Errorf("adopting sent %d requests", n)
						}
						return nil
					},
				),
			},
			{
				// Verizon delegates another prefix: the router's row keeps the
				// old address, and the plan moves it.
				PreConfig: func() { f.r.Set(connIPv6Page, "ipv6_wan_prefix", "2001:db8:0:200::") },
				Config:    relative,
				Check: resource.ComposeTestCheckFunc(
					noAddress,
					func(*tfstate.State) error {
						defer f.r.Lock()()
						last := f.r.DB[len(f.r.DB)-1]
						body, _ := last["body"].([]any)
						if len(body) != 1 {
							t.Fatalf("the rotation sent %v", last)
						}
						e, _ := body[0].(map[string]any)
						if e["type"] != "update" || e["privateIP"] != "2001:db8:0:200:be24:11ff:fe0b:769e" {
							t.Errorf("the rotation sent %v", e)
						}
						return nil
					},
				),
			},
			{
				Config: fakeConfig + `resource "cr1000_pinholes" "this" {
  rules = [
    { internal_address = "2001:db8:0:200::5", protocol = "tcp", ports = ["2022"] },
  ]
}`,
				ExpectError: regexp.MustCompile(`lies in the router's delegated prefix`),
			},
		},
	})
}
