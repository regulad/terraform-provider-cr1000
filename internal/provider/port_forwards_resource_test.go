// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"
)

// rulesTableFake is a fake router with two services, Pelican and HTTP, a
// schedule rule, Night, and the given rows.
func rulesTableFake(table string, rows []map[string]any, unnamed ...map[string]any) *rulesFake {
	f := newRulesFake()
	defer f.r.Lock()()
	f.r.Tables["portrule"] = append([]map[string]any{
		{"id": 2, "name": "HTTP", "description": "Web Server", "used": 0, "ports": []any{rulesItem(2, 1, 0, "", 1, "80", "")}},
		{"id": 21, "name": "Pelican", "description": "", "used": 0, "ports": []any{
			rulesItem(22, 1, 2, "45500:45599", 2, "45500:45599", ""),
			rulesItem(23, 2, 2, "45500:45599", 2, "45500:45599", ""),
		}},
	}, unnamed...)
	f.r.Tables["schedulerule"] = []map[string]any{
		{"id": 7, "name": "Night", "type": "1", "schedules": []any{map[string]any{
			"day": "Mon", "times": []any{map[string]any{"start": "22:00", "end": "06:00"}},
		}}},
	}
	f.r.Tables[table] = rows
	return f
}

// rulesLastEdit returns the body of the last db.cgi request, an edit batch of to.
func rulesLastEdit(t *testing.T, f *rulesFake, to string) []map[string]any {
	t.Helper()
	defer f.r.Lock()()
	if len(f.r.DB) == 0 {
		t.Fatal("no db.cgi request was sent")
	}
	last := f.r.DB[len(f.r.DB)-1]
	if last["type"] != "edit" || last["to"] != to {
		t.Fatalf("the last request is %v", last)
	}
	items, _ := last["body"].([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}

// rulesJSON is v as compact JSON, its keys sorted, for comparing requests.
func rulesJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

const forwardAdopted = `resource "cr1000_port_forwards" "this" {
  rules = [
    { name = "HTTP", protocol = "tcp", ports = ["80"], internal_address = "192.168.1.10" },
    { name = "HTTPS", protocol = "both", ports = ["443"], internal_address = "192.168.1.10" },
  ]
}`

func forwardFake() *rulesFake {
	return rulesTableFake("forwardrule", []map[string]any{
		{"id": 2, "enable": 1, "name": "HTTP", "privateIP": "192.168.1.10", "port_rule_id": 45, "schedule_rule_id": 0, "forward_port": 0, "snat_enable": -1, "snat_id": -1},
		{"id": 3, "enable": 1, "name": "HTTPS", "privateIP": "192.168.1.10", "port_rule_id": 23, "schedule_rule_id": 0, "forward_port": 0, "snat_enable": -1, "snat_id": -1},
	},
		map[string]any{"id": 23, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(25, 8, 0, "", 1, "443", "")}},
		map[string]any{"id": 45, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(47, 1, 0, "", 1, "80", "")}},
	)
}

func TestPortForwardsResource(t *testing.T) {
	f := forwardFake()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, f.r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + forwardAdopted,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_port_forwards.this", "rules.#", "2"),
					func(*tfstate.State) error {
						if n := rulesDBCount(f.r); n != 0 {
							t.Errorf("adopting sent %d requests", n)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_port_forwards.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// HTTP changes in place; HTTPS goes; a rule on a service and
				// one on typed ports come.
				Config: fakeConfig + `resource "cr1000_port_forwards" "this" {
  rules = [
    { name = "HTTP", protocol = "tcp", ports = ["80"], internal_address = "192.168.1.20", forward_port = 8080, schedule = "Night" },
    { name = "Pelican", service = "Pelican", internal_address = "192.168.1.30", enabled = false },
    { name = "Game", protocol = "udp", ports = ["1000-1010", "999"], internal_address = "192.168.1.40" },
  ]
}`,
				Check: func(*tfstate.State) error {
					if n := rulesDBCount(f.r); n != 1 {
						t.Errorf("the change sent %d requests, not one batch", n)
					}
					body := rulesLastEdit(t, f, "forwardrule")
					want := []string{
						`{"enable":"0","forward_port":0,"name":"Pelican","port_rule_id":21,"privateIP":"192.168.1.30","schedule_rule_id":"0","type":"create"}`,
						`{"enable":"1","forward_port":0,"name":"Game","ports":[{"dest_port":"999","dest_type":1,"source_port":"","source_type":0,"type":2},` +
							`{"dest_port":"1000:1010","dest_type":2,"source_port":"","source_type":0,"type":2}],"privateIP":"192.168.1.40","schedule_rule_id":"0","type":"create"}`,
						`{"enable":"1","forward_port":"8080","id":2,"name":"HTTP","port_rule_id":45,"ports":[{"dest_port":"80","dest_type":1,"source_port":"",` +
							`"source_type":0,"type":1}],"privateIP":"192.168.1.20","schedule_rule_id":"7","type":"update"}`,
						`{"id":3,"port_rule_id":23,"type":"delete"}`,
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
				// No rules: port forwarding is off.
				Config: fakeConfig + `resource "cr1000_port_forwards" "this" {
  rules = []
}`,
				Check: func(*tfstate.State) error {
					defer f.r.Lock()()
					if n := len(f.r.Tables["forwardrule"]); n != 0 {
						t.Errorf("%d rules remain", n)
					}
					return nil
				},
			},
		},
	})
}

func TestPortForwardsResourceValidation(t *testing.T) {
	f := forwardFake()
	cases := []struct{ rules, want string }{
		{`{ protocol = "tcp", ports = ["80"], internal_address = "192.168.1.2" },
    { protocol = "both", ports = ["70-90"], internal_address = "192.168.1.3" }`, `Colliding`},
		{`{ protocol = "tcp", service = "HTTP", internal_address = "192.168.1.2" }`, `either\s+protocol\s+and\s+ports,\s+or\s+service`},
		{`{ protocol = "gre", ports = ["1"], internal_address = "192.168.1.2" }`, `no\s+ports`},
		{`{ protocol = "tcp", ports = ["80"], forward_port = 80, internal_address = "192.168.1.2" }`, `leave\s+it\s+unset`},
		{`{ protocol = "tcp", ports = ["80"], internal_address = "127.0.0.1" }`, `IPv4\s+address`},
		{`{ protocol = "tcp", ports = ["90-80"], internal_address = "192.168.1.2" }`, `after\s+its\s+start`},
	}
	var steps []resource.TestStep
	for _, c := range cases {
		steps = append(steps, resource.TestStep{
			Config:      fakeConfig + "resource \"cr1000_port_forwards\" \"this\" {\n  rules = [\n    " + c.rules + "\n  ]\n}",
			ExpectError: regexp.MustCompile(c.want),
			PlanOnly:    true,
		})
	}
	// A reserved port is refused at apply, from the page's reservePort.
	steps = append(steps, resource.TestStep{
		Config:      fakeConfig + `resource "cr1000_port_forwards" "this" { rules = [{ protocol = "tcp", ports = ["4500-4600"], internal_address = "192.168.1.2" }] }`,
		ExpectError: regexp.MustCompile(`TCP\s+port\s+4577`),
	})
	steps = append(steps, resource.TestStep{
		Config:      fakeConfig + `resource "cr1000_port_forwards" "this" { rules = [{ service = "Nope", internal_address = "192.168.1.2" }] }`,
		ExpectError: regexp.MustCompile(`no\s+service\s+named\s+"Nope"`),
	})
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: withFakeRouter(t, f.r), Steps: steps})
}
