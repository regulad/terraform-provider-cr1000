// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"
)

func triggerFake() *rulesFake {
	return rulesTableFake("triggerrule", []map[string]any{
		{
			"id": 5, "enable": 1, "name": "Game", "schedule_rule_id": 0,
			"outgoing_ports": []any{map[string]any{"id": 31, "type": 1, "source_type": 0, "dest_type": 2, "dest_port": "6000:6010"}},
			"incoming_ports": []any{map[string]any{"id": 32, "type": 1, "source_type": 0, "dest_type": 2, "dest_port": "7000:7000"}},
		},
	})
}

func TestPortTriggersResource(t *testing.T) {
	f := triggerFake()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, f.r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_port_triggers" "this" {
  rules = [
    { name = "Game", protocol = "tcp", trigger_ports = "6000-6010", forward_ports = "7000" },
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
				ResourceName:      "cr1000_port_triggers.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// Game changes in place, keeping its item ids; Voice comes.
				Config: fakeConfig + `resource "cr1000_port_triggers" "this" {
  rules = [
    { name = "Game", protocol = "both", trigger_ports = "6000-6010", forward_ports = "7000", schedule = "Night", enabled = false },
    { name = "Voice", protocol = "udp", trigger_ports = "5060", forward_ports = "10000-10100" },
  ]
}`,
				Check: func(*tfstate.State) error {
					body := rulesLastEdit(t, f, "triggerrule")
					want := []string{
						`{"enable":"1","incoming_ports":[{"dest_port":"10000:10100","dest_type":2,"source_type":0,"type":2}],"name":"Voice",` +
							`"outgoing_ports":[{"dest_port":"5060:5060","dest_type":2,"source_type":0,"type":2}],"schedule_rule_id":0,"type":"create"}`,
						`{"enable":"0","id":5,"incoming_ports":[{"dest_port":"7000:7000","dest_type":2,"id":32,"source_type":0,"type":8}],"name":"Game",` +
							`"outgoing_ports":[{"dest_port":"6000:6010","dest_type":2,"id":31,"source_type":0,"type":8}],"schedule_rule_id":7,"type":"update"}`,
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
				Config: fakeConfig + `resource "cr1000_port_triggers" "this" {
  rules = []
}`,
				Check: func(*tfstate.State) error {
					body := rulesLastEdit(t, f, "triggerrule")
					if len(body) != 2 || body[0]["type"] != "delete" || len(body[0]) != 2 {
						t.Errorf("the batch is %v", rulesJSON(body))
					}
					defer f.r.Lock()()
					if n := len(f.r.Tables["triggerrule"]); n != 0 {
						t.Errorf("%d rules remain", n)
					}
					return nil
				},
			},
		},
	})
}

func TestPortTriggersResourceValidation(t *testing.T) {
	f := triggerFake()
	cases := []struct{ rules, want string }{
		{`{ name = "A", protocol = "tcp", trigger_ports = "4560-4570", forward_ports = "80" }`, `hold\s+4567\s+or\s+4577`},
		{`{ name = "A", protocol = "tcp", trigger_ports = "80", forward_ports = "80" },
    { name = "B", protocol = "tcp", trigger_ports = "80", forward_ports = "80" }`, `same\s+protocol,\s+ports,\s+and\s+schedule`},
		{`{ name = "a b", protocol = "tcp", trigger_ports = "80", forward_ports = "80" }`, `must\s+hold\s+only`},
		{`{ name = "A", protocol = "tcp", trigger_ports = "80-80", forward_ports = "80" }`, `after\s+its\s+start`},
	}
	var steps []resource.TestStep
	for _, c := range cases {
		steps = append(steps, resource.TestStep{
			Config:      fakeConfig + "resource \"cr1000_port_triggers\" \"this\" {\n  rules = [\n    " + c.rules + "\n  ]\n}",
			ExpectError: regexp.MustCompile(c.want),
			PlanOnly:    true,
		})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: withFakeRouter(t, f.r), Steps: steps})
}
