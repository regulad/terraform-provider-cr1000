// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"
)

func staticNATFake() *rulesFake {
	f := rulesTableFake("staticnat", []map[string]any{
		{"id": 4, "enable": 1, "privateIP": "192.168.1.10", "publicIP": "203.0.113.9", "enable_portf": 1, "port_rule": "2,60"},
	},
		map[string]any{"id": 60, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(61, 1, 0, "", 2, "100:200", "")}},
	)
	defer f.r.Lock()()
	f.r.Tables["portrule"][0]["used"] = 1
	return f
}

func TestStaticNATResource(t *testing.T) {
	f := staticNATFake()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, f.r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_static_nat" "this" {
  rules = [
    {
      internal_address = "192.168.1.10"
      public_address   = "203.0.113.9"
      port_forwarding  = true
      services         = ["HTTP"]
      tcp_ports        = ["100-200"]
    },
  ]
}`,
				Check: func(*tfstate.State) error {
					if n := rulesDBCount(f.r); n != 0 {
						t.Errorf("adopting sent %d requests", n)
					}
					return nil
				},
			},
			{
				ResourceName:      "cr1000_static_nat.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// The rule keeps its typed port, swaps HTTP for Pelican and gains
				// a typed port; a second rule comes.
				Config: fakeConfig + `resource "cr1000_static_nat" "this" {
  rules = [
    {
      internal_address = "192.168.1.10"
      public_address   = "203.0.113.9"
      port_forwarding  = true
      services         = ["Pelican"]
      tcp_ports        = ["100-200"]
      udp_ports        = ["5000"]
    },
    { internal_address = "192.168.1.11", public_address = "203.0.113.10", port_forwarding = false },
  ]
}`,
				Check: func(*tfstate.State) error {
					body := rulesLastEdit(t, f, "staticnat")
					want := []string{
						`{"enable":"1","enable_portf":"0","port_rule":"","ports":[],"privateIP":"192.168.1.11","publicIP":"203.0.113.10","type":"create"}`,
						`{"enable":"1","enable_portf":"1","id":4,"port_rule":"60,21","ports":[{"description":"","id":"new0","name":"",` +
							`"ports":[{"dest_port":"5000","dest_type":1,"source_port":"","source_type":0,"type":2}]}],` +
							`"privateIP":"192.168.1.10","publicIP":"203.0.113.9","type":"update"}`,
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
			},
			{
				Config: fakeConfig + `resource "cr1000_static_nat" "this" {
  rules = []
}`,
				Check: func(*tfstate.State) error {
					body := rulesLastEdit(t, f, "staticnat")
					if len(body) != 2 || rulesJSON(body[0]) != `{"id":4,"type":"delete"}` {
						t.Errorf("the batch is %v", rulesJSON(body))
					}
					defer f.r.Lock()()
					if n := len(f.r.Tables["staticnat"]); n != 0 {
						t.Errorf("%d rules remain", n)
					}
					return nil
				},
			},
		},
	})
}

func TestStaticNATResourceValidation(t *testing.T) {
	f := staticNATFake()
	cases := []struct{ rules, want string }{
		{`{ internal_address = "192.168.1.2", public_address = "203.0.113.1", port_forwarding = false },
    { internal_address = "192.168.1.2", public_address = "203.0.113.2", port_forwarding = false }`, `internal_address\s+192\.168\.1\.2`},
		{`{ internal_address = "192.168.1.2", public_address = "240.0.0.1", port_forwarding = false }`, `below\s+240`},
		{`{ internal_address = "192.168.1.2", public_address = "203.0.113.1", udp_ports = ["0"], port_forwarding = true }`, `from\s+1\s+to\s+65535`},
	}
	var steps []resource.TestStep
	for _, c := range cases {
		steps = append(steps, resource.TestStep{
			Config:      fakeConfig + "resource \"cr1000_static_nat\" \"this\" {\n  rules = [\n    " + c.rules + "\n  ]\n}",
			ExpectError: regexp.MustCompile(c.want),
			PlanOnly:    true,
		})
	}
	steps = append(steps, resource.TestStep{
		Config:      fakeConfig + `resource "cr1000_static_nat" "this" { rules = [{ internal_address = "198.51.100.2", public_address = "203.0.113.1", port_forwarding = false }] }`,
		ExpectError: regexp.MustCompile(`WAN\s+address`),
	})
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: withFakeRouter(t, f.r), Steps: steps})
}
