// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// rulesFake is a fake router whose rule pages render, and whose db.cgi
// keeps, the port rule, forward, pinhole, trigger, static NAT and schedule
// tables, as the rule pages show the router doing: a forward or pinhole sent
// with ports gets an unnamed port rule of its own, which counts it as used,
// and a static NAT rule's typed ports become unnamed port rules listed in its
// port_rule. It refuses (failing the test) a portrule delete whose used isn't
// 0, and ports sent for a named port rule.
type rulesFake struct {
	r                  *fakerouter.Router
	nextRule, nextItem int
	nextRow            int
}

func newRulesFake() *rulesFake {
	f := &rulesFake{r: fakerouter.New(), nextRule: 100, nextItem: 200, nextRow: 300}
	r := f.r
	r.HandleTable("schedulerule", "id", false)
	r.OnDB = f.onDB
	wrap := func(key, table string) func() any {
		return func() any { return map[string]any{key: r.Rows(table)()} }
	}
	defer r.Lock()()
	// A delegated prefix that holds none of the tests' literal addresses.
	r.Cfg[connIPv6Page] = map[string]string{"ipv6_wan_prefix": "2001:db8:ffff:ff00::", "ipv6_wan_prefix_len": "56"}
	r.ROD[portRulePage] = map[string]any{"portrules": wrap("portrules", "portrule")}
	r.ROD[portForwardPage] = map[string]any{
		"portforwardings":          wrap("portforwardings", "forwardrule"),
		"readonly_portforwardings": []any{},
		"upnpportforwardings":      []any{map[string]any{"eport": "31774", "ip": "192.168.1.50", "iport": "31774", "proto": "UDP"}, nil},
		"reservePort":              []any{4577, 4567},
		"portrules":                wrap("portrules", "portrule"),
		"schedulerules":            wrap("schedulerules", "schedulerule"),
	}
	r.ROD[pinholesPage] = map[string]any{
		"pinholes":      wrap("pinholes", "pinholerule"),
		"portrules":     wrap("portrules", "portrule"),
		"schedulerules": wrap("schedulerules", "schedulerule"),
	}
	r.ROD[portTriggerPage] = map[string]any{
		"porttriggers":  wrap("porttriggers", "triggerrule"),
		"portrules":     wrap("portrules", "portrule"),
		"schedulerules": wrap("schedulerules", "schedulerule"),
	}
	r.ROD[staticNATPage] = map[string]any{
		"staticnats": wrap("staticNAT", "staticnat"),
		"portrules":  wrap("portrules", "portrule"),
	}
	r.Cfg[staticNATPage] = map[string]string{"wan_proto": "dhcp", "wan_dhcp4_addr": "198.51.100.2", "uci_wan_dhcp4_addr": ""}
	r.ROD[rulesACLPage] = map[string]any{
		"accesscontrols": wrap("accesscontrols", "accesscontrol"),
		"netobjs":        map[string]any{"networkobjs": []any{}},
		"portrules":      wrap("portrules", "portrule"),
		"schedulerules":  wrap("schedulerules", "schedulerule"),
	}
	return f
}

func rulesKey(v any) string { return fmt.Sprint(v) }

// rulesNum is a value as the router stores enable and ids: a number.
func rulesNum(v any) any {
	if s, ok := v.(string); ok {
		var n int
		if _, err := fmt.Sscan(s, &n); err == nil {
			return n
		}
	}
	return v
}

func (f *rulesFake) find(table string, id any) (int, map[string]any) {
	for i, row := range f.r.Tables[table] {
		if rulesKey(row["id"]) == rulesKey(id) {
			return i, row
		}
	}
	return -1, nil
}

func (f *rulesFake) newItems(sent any) []any {
	list, _ := sent.([]any)
	out := make([]any, 0, len(list))
	for _, it := range list {
		m, _ := it.(map[string]any)
		item := map[string]any{}
		for k, v := range m {
			item[k] = v
		}
		f.nextItem++
		item["id"] = f.nextItem
		out = append(out, item)
	}
	return out
}

// newUnnamed makes an unnamed port rule of items, used used times.
func (f *rulesFake) newUnnamed(items any, used int) int {
	f.nextRule++
	f.r.Tables["portrule"] = append(f.r.Tables["portrule"], map[string]any{
		"id": f.nextRule, "name": "", "description": "", "used": used, "ports": f.newItems(items),
	})
	return f.nextRule
}

// use counts a reference to a port rule; an unnamed one no longer used goes.
func (f *rulesFake) use(id any, delta int) {
	i, row := f.find("portrule", id)
	if row == nil {
		return
	}
	var used int
	_, _ = fmt.Sscan(rulesKey(row["used"]), &used)
	used += delta
	row["used"] = used
	if used <= 0 && row["name"] == "" {
		f.r.Tables["portrule"] = append(f.r.Tables["portrule"][:i], f.r.Tables["portrule"][i+1:]...)
	}
}

func (f *rulesFake) onDB(_ *fakerouter.Router, req map[string]any) error {
	to, _ := req["to"].(string)
	op, _ := req["type"].(string)
	if to == "portrule" {
		body, ok := req["body"].(map[string]any)
		if !ok {
			return fmt.Errorf("a portrule body isn't an object")
		}
		return f.portRuleOp(op, body)
	}
	switch to {
	case "forwardrule", "pinholerule", "triggerrule", "staticnat":
	default:
		return fmt.Errorf("no table %q", to)
	}
	if op != "edit" {
		return fmt.Errorf("%s takes edit batches, got %q", to, op)
	}
	items, ok := req["body"].([]any)
	if !ok {
		return fmt.Errorf("an edit's body isn't a list")
	}
	for _, it := range items {
		e, ok := it.(map[string]any)
		if !ok {
			return fmt.Errorf("an edit's item isn't an object")
		}
		itemOp, _ := e["type"].(string)
		if err := f.rowOp(to, itemOp, e); err != nil {
			return err
		}
	}
	return nil
}

func (f *rulesFake) portRuleOp(op string, body map[string]any) error {
	switch op {
	case "create":
		f.nextRule++
		f.r.Tables["portrule"] = append(f.r.Tables["portrule"], map[string]any{
			"id": f.nextRule, "name": body["name"], "description": body["description"], "used": 0, "ports": f.newItems(body["ports"]),
		})
	case "update":
		_, row := f.find("portrule", body["id"])
		if row == nil {
			return fmt.Errorf("portrule update of %v: no such rule", body["id"])
		}
		row["name"], row["description"] = body["name"], body["description"]
		sent, _ := body["ports"].([]any)
		var kept []any
		existing, _ := row["ports"].([]any)
		for _, e := range existing {
			item, _ := e.(map[string]any)
			keep := true
			for _, s := range sent {
				sm, _ := s.(map[string]any)
				if sm["id"] == nil || rulesKey(sm["id"]) != rulesKey(item["id"]) {
					continue
				}
				if len(sm) == 1 {
					keep = false
					break
				}
				for k, v := range sm {
					item[k] = v
				}
			}
			if keep {
				kept = append(kept, item)
			}
		}
		var fresh []any
		for _, s := range sent {
			if sm, _ := s.(map[string]any); sm["id"] == nil {
				fresh = append(fresh, sm)
			}
		}
		row["ports"] = append(kept, f.newItems(fresh)...)
	case "delete":
		i, row := f.find("portrule", body["id"])
		if row == nil {
			return fmt.Errorf("portrule delete of %v: no such rule", body["id"])
		}
		if rulesKey(row["used"]) != "0" {
			return fmt.Errorf("portrule delete of %v: it is in use", body["id"])
		}
		f.r.Tables["portrule"] = append(f.r.Tables["portrule"][:i], f.r.Tables["portrule"][i+1:]...)
	default:
		return fmt.Errorf("portrule: unknown operation %q", op)
	}
	return nil
}

// fields are the columns each table keeps from a create or update.
var rulesFakeFields = map[string][]string{
	"forwardrule": {"name", "privateIP", "forward_port"},
	"pinholerule": {"publicIP", "publicDomain", "privateIP"},
	"triggerrule": {"name", "outgoing_ports", "incoming_ports"},
	"staticnat":   {"privateIP", "publicIP"},
}

func (f *rulesFake) rowOp(table, op string, e map[string]any) error {
	switch op {
	case "create":
		f.nextRow++
		row := map[string]any{"id": f.nextRow, "enable": rulesNum(e["enable"])}
		for _, k := range rulesFakeFields[table] {
			row[k] = e[k]
		}
		rulesExpand(table, row)
		switch table {
		case "forwardrule", "pinholerule":
			row["schedule_rule_id"] = rulesNum(e["schedule_rule_id"])
			if e["ports"] != nil {
				row["port_rule_id"] = f.newUnnamed(e["ports"], 1)
			} else {
				row["port_rule_id"] = e["port_rule_id"]
				f.use(e["port_rule_id"], 1)
			}
			if table == "forwardrule" {
				row["snat_enable"], row["snat_id"] = -1, -1
			}
		case "triggerrule":
			row["schedule_rule_id"] = rulesNum(e["schedule_rule_id"])
			row["outgoing_ports"], row["incoming_ports"] = f.newItems(e["outgoing_ports"]), f.newItems(e["incoming_ports"])
		case "staticnat":
			row["enable_portf"] = rulesNum(e["enable_portf"])
			row["port_rule"] = f.natRefs(e, nil)
		}
		f.r.Tables[table] = append(f.r.Tables[table], row)
	case "update":
		_, row := f.find(table, e["id"])
		if row == nil {
			return fmt.Errorf("%s update of %v: no such row", table, e["id"])
		}
		row["enable"] = rulesNum(e["enable"])
		for _, k := range rulesFakeFields[table] {
			row[k] = e[k]
		}
		rulesExpand(table, row)
		switch table {
		case "forwardrule", "pinholerule":
			row["schedule_rule_id"] = rulesNum(e["schedule_rule_id"])
			if rulesKey(e["port_rule_id"]) != rulesKey(row["port_rule_id"]) {
				f.use(row["port_rule_id"], -1)
				f.use(e["port_rule_id"], 1)
				row["port_rule_id"] = e["port_rule_id"]
			}
			if e["ports"] != nil {
				_, pr := f.find("portrule", e["port_rule_id"])
				if pr == nil || pr["name"] != "" {
					return fmt.Errorf("%s update sent ports for port rule %v, which isn't an unnamed one", table, e["port_rule_id"])
				}
				pr["ports"] = f.newItems(e["ports"])
			}
		case "triggerrule":
			row["schedule_rule_id"] = rulesNum(e["schedule_rule_id"])
			for _, k := range []string{"outgoing_ports", "incoming_ports"} {
				items, _ := e[k].([]any)
				for _, it := range items {
					if m, _ := it.(map[string]any); m["id"] == nil {
						return fmt.Errorf("triggerrule update sent %s without its item id", k)
					}
				}
			}
		case "staticnat":
			row["enable_portf"] = rulesNum(e["enable_portf"])
			row["port_rule"] = f.natRefs(e, row)
		}
	case "delete":
		i, row := f.find(table, e["id"])
		if row == nil {
			return fmt.Errorf("%s delete of %v: no such row", table, e["id"])
		}
		switch table {
		case "forwardrule":
			if rulesKey(e["port_rule_id"]) != rulesKey(row["port_rule_id"]) {
				return fmt.Errorf("forwardrule delete of %v sent port_rule_id %v, not %v", e["id"], e["port_rule_id"], row["port_rule_id"])
			}
			f.use(row["port_rule_id"], -1)
		case "pinholerule":
			f.use(row["port_rule_id"], -1)
		case "staticnat":
			for _, id := range strings.Split(rulesKey(row["port_rule"]), ",") {
				if id != "" {
					f.use(id, -1)
				}
			}
		}
		f.r.Tables[table] = append(f.r.Tables[table][:i], f.r.Tables[table][i+1:]...)
	default:
		return fmt.Errorf("%s: unknown operation %q", table, op)
	}
	return nil
}

// rulesExpand writes a pinhole's internal address in full, as the router's
// own rows hold them, so that tests see an address read back in another form
// than the configuration's.
func rulesExpand(table string, row map[string]any) {
	if table != "pinholerule" {
		return
	}
	if a, err := netip.ParseAddr(fmt.Sprint(row["privateIP"])); err == nil && a.Is6() {
		row["privateIP"] = a.StringExpanded()
	}
}

// natRefs is a static NAT rule's port_rule after a create or update: the
// ids sent, then an unnamed port rule for each typed port; references
// counted, the old ones (old nil for a create) released.
func (f *rulesFake) natRefs(e map[string]any, old map[string]any) string {
	var ids []string
	for _, id := range strings.Split(rulesKey(e["port_rule"]), ",") {
		if id != "" {
			ids = append(ids, id)
		}
	}
	objs, _ := e["ports"].([]any)
	for _, o := range objs {
		m, _ := o.(map[string]any)
		ids = append(ids, fmt.Sprint(f.newUnnamed(m["ports"], 0)))
	}
	for _, id := range ids {
		f.use(id, 1)
	}
	if old != nil {
		for _, id := range strings.Split(rulesKey(old["port_rule"]), ",") {
			if id != "" {
				f.use(id, -1)
			}
		}
	}
	return strings.Join(ids, ",")
}

// rulesDBSince returns the db.cgi requests sent after the first n.
func rulesDBSince(r *fakerouter.Router, n int) []map[string]any {
	defer r.Lock()()
	return append([]map[string]any(nil), r.DB[n:]...)
}

func rulesDBCount(r *fakerouter.Router) int {
	defer r.Lock()()
	return len(r.DB)
}

// rulesItem is a port item as the router stores one.
func rulesItem(id, typ, sourceType int, sourcePort string, destType int, destPort, field1 string) map[string]any {
	return map[string]any{
		"id": id, "type": typ, "extype": 0, "source_type": sourceType, "exsource_type": 0, "source_port": sourcePort,
		"dest_type": destType, "exdest_type": 0, "dest_port": destPort, "field1": field1, "field2": 0, "field3": 0,
	}
}

const svcAdopted = `resource "cr1000_services" "this" {
  services = {
    Pelican = {
      ports = [
        { protocol = "tcp", source_ports = "45500-45599", destination_ports = "45500-45599" },
        { protocol = "udp", source_ports = "45500-45599", destination_ports = "45500-45599" },
      ]
    }
  }
}`

func svcFake() *rulesFake {
	f := newRulesFake()
	defer f.r.Lock()()
	f.r.Tables["portrule"] = []map[string]any{
		{"id": 1, "name": "FTP", "description": "File Transfer", "used": 0, "ports": []any{rulesItem(1, 1, 0, "", 1, "21", "")}},
		{"id": 2, "name": "HTTP", "description": "Web Server", "used": 0, "ports": []any{rulesItem(2, 1, 0, "", 1, "80", "")}},
		{"id": 6, "name": "Ping", "description": "ICMP Echo Request", "used": 0, "ports": []any{rulesItem(6, 3, -1, "", -1, "", "8/0")}},
		{"id": 13, "name": "", "description": "", "used": 0, "ports": []any{rulesItem(13, 1, 0, "", 1, "636", "")}},
		{"id": 21, "name": "Pelican", "description": "", "used": 0, "ports": []any{
			rulesItem(22, 1, 2, "45500:45599", 2, "45500:45599", ""),
			rulesItem(23, 2, 2, "45500:45599", 2, "45500:45599", ""),
		}},
		{"id": 23, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(25, 8, 0, "", 1, "443", "")}},
	}
	f.r.Tables["forwardrule"] = []map[string]any{
		{"id": 3, "enable": 1, "name": "HTTPS", "privateIP": "192.168.1.10", "port_rule_id": 23, "schedule_rule_id": 0, "forward_port": 0, "snat_enable": -1, "snat_id": -1},
	}
	return f
}

func TestServicesResource(t *testing.T) {
	f := svcFake()
	r := f.r
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting what the router has writes nothing, and leaves the
				// factory services and unnamed port rules alone.
				Config: fakeConfig + svcAdopted,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_services.this", "services.%", "1"),
					resource.TestCheckResourceAttr("cr1000_services.this", "factory_services.%", "3"),
					resource.TestCheckResourceAttr("cr1000_services.this", "factory_services.Ping.ports.0.icmp_type", "8"),
					resource.TestCheckResourceAttr("cr1000_services.this", "factory_services.FTP.description", "File Transfer"),
					func(*tfstate.State) error {
						if n := rulesDBCount(r); n != 0 {
							t.Errorf("adopting sent %d requests", n)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_services.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
			{
				// A new service is created; a changed one is updated in place,
				// its kept item edited under its id and its dropped one removed.
				Config: fakeConfig + `resource "cr1000_services" "this" {
  services = {
    Pelican = {
      description = "Game server"
      ports = [
        { protocol = "tcp", destination_ports = "45500-45510" },
      ]
    }
    Game = {
      ports = [
        { protocol = "udp", source_ports = "1000", destination_ports = "2000-2010" },
        { protocol = "icmp", icmp_type = 8, icmp_code = 0 },
        { protocol = "icmp", icmp_type = 13, icmp_code = 0 },
        { protocol = "other", protocol_number = 47 },
        { protocol = "esp" },
      ]
    }
  }
}`,
				Check: func(*tfstate.State) error {
					sent := rulesDBSince(r, 0)
					if len(sent) != 2 {
						t.Fatalf("sent %v", sent)
					}
					create, update := sent[0], sent[1]
					if create["type"] != "create" || create["to"] != "portrule" {
						t.Errorf("first sent %v", create)
					}
					body, _ := create["body"].(map[string]any)
					if body["name"] != "Game" || body["description"] != "" {
						t.Errorf("created %v", body)
					}
					items, _ := body["ports"].([]any)
					var shapes []string
					for _, it := range items {
						m, _ := it.(map[string]any)
						if m["id"] != nil || m["extype"] != float64(0) {
							t.Errorf("a new item is %v", m)
						}
						shapes = append(shapes, fmt.Sprintf("%v/%v/%v/%v/%v/%v/%v/%v", m["type"], m["source_type"], m["source_port"],
							m["dest_type"], m["dest_port"], m["field1"], m["field2"], m["field3"]))
					}
					want := []string{
						"2/1/1000/2/2000:2010///", "3/<nil>//<nil>//-1/13/0", "3/<nil>//<nil>//8/0//",
						"5/<nil>//<nil>////", "7/<nil>//<nil>//47//",
					}
					if strings.Join(shapes, " ") != strings.Join(want, " ") {
						t.Errorf("the new items are\n%v\nwant\n%v", shapes, want)
					}
					if update["type"] != "update" {
						t.Errorf("second sent %v", update)
					}
					ub, _ := update["body"].(map[string]any)
					if ub["id"] != float64(21) || ub["description"] != "Game server" || ub["used"] != float64(0) {
						t.Errorf("updated %v", ub)
					}
					updatedItems, _ := ub["ports"].([]any)
					if len(updatedItems) != 2 {
						t.Fatalf("the update's items are %v", updatedItems)
					}
					edited, _ := updatedItems[0].(map[string]any)
					removed, _ := updatedItems[1].(map[string]any)
					if edited["id"] != float64(22) || edited["source_type"] != float64(0) || edited["source_port"] != "(none)" ||
						edited["dest_port"] != "45500:45510" || edited["field1"] != "(none)" {
						t.Errorf("the edited item is %v", edited)
					}
					if len(removed) != 1 || removed["id"] != float64(23) {
						t.Errorf("the removed item is %v", removed)
					}
					return nil
				},
			},
			{
				// No services of its own: they go; the factory services stay.
				Config: fakeConfig + `resource "cr1000_services" "this" {
  services = {}
}`,
				Check: func(*tfstate.State) error {
					defer r.Lock()()
					var names []string
					for _, row := range r.Tables["portrule"] {
						names = append(names, fmt.Sprint(row["name"]))
					}
					if got := strings.Join(names, ","); got != "FTP,HTTP,Ping,," {
						t.Errorf("the port rules are %q", got)
					}
					return nil
				},
			},
			{
				// Named, the factory services are managed: HTTP goes, FTP changes.
				Config: fakeConfig + `resource "cr1000_services" "this" {
  services = {}
  factory_services = {
    FTP  = { description = "File Transfer", ports = [{ protocol = "tcp", destination_ports = "20-21" }] }
    Ping = { description = "ICMP Echo Request", ports = [{ protocol = "icmp", icmp_type = 8, icmp_code = 0 }] }
  }
}`,
				Check: func(*tfstate.State) error {
					defer r.Lock()()
					var names []string
					for _, row := range r.Tables["portrule"] {
						if row["name"] != "" {
							names = append(names, fmt.Sprint(row["name"]))
						}
					}
					if got := strings.Join(names, ","); got != "FTP,Ping" {
						t.Errorf("the services are %q", got)
					}
					return nil
				},
			},
		},
	})
}

func TestServicesResourceRefusesInUse(t *testing.T) {
	f := svcFake()
	defer func() {
		defer f.r.Lock()()
		if len(f.r.DB) != 0 {
			t.Errorf("the refused plan sent %v", f.r.DB)
		}
	}()
	func() {
		defer f.r.Lock()()
		f.r.Tables["forwardrule"][0]["port_rule_id"] = 21
		f.r.Tables["portrule"][4]["used"] = 1
	}()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, f.r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_services" "this" { services = {} }`,
				ExpectError: regexp.MustCompile(`"Pelican" \(port rule 21\) is used 1 time\(s\), by port forward 3\s+\("HTTPS" to\s+192\.168\.1\.10\)`),
			},
		},
	})
}

func TestServicesResourceValidation(t *testing.T) {
	f := svcFake()
	cases := []struct{ body, want string }{
		{`services = { HTTP = { ports = [{ protocol = "tcp", destination_ports = "80" }] } }`, `none of`},
		{`services = { X = { ports = [{ protocol = "tcp" }] } }`, `any to any`},
		{`services = { X = { ports = [{ protocol = "tcp", destination_ports = "4567" }] } }`, `can't\s+be\s+blocked`},
		{`services = { X = { ports = [{ protocol = "icmp", icmp_type = 8 }] } }`, `needs\s+icmp_type\s+and\s+icmp_code`},
		{`services = { X = { ports = [{ protocol = "gre", destination_ports = "1" }] } }`, `takes\s+no\s+ports`},
		{`services = { "a b" = { ports = [{ protocol = "esp" }] } }`, `must\s+hold\s+only`},
		{`services = { X = { ports = [{ protocol = "udp", destination_ports = "9-1" }] } }`, `end\s+must\s+be\s+after`},
		{`services = { X = { description = " x", ports = [{ protocol = "esp" }] } }`, `start\s+or\s+end\s+with\s+a\s+space`},
	}
	var steps []resource.TestStep
	for _, c := range cases {
		steps = append(steps, resource.TestStep{
			Config:      fakeConfig + `resource "cr1000_services" "this" {` + "\n" + c.body + "\n}",
			ExpectError: regexp.MustCompile(c.want),
			PlanOnly:    true,
		})
	}
	resource.UnitTest(t, resource.TestCase{ProtoV6ProviderFactories: withFakeRouter(t, f.r), Steps: steps})
}

// The CR1000B's rule tables as captured on 2026-12-13 (docs/snapshot in
// regulad/homelab), with its LAN addresses replaced by 192.168.1.0/24 and
// 2001:db8::/32 ones: the factory services, a named one (Pelican), two
// unnamed ones nothing uses (13 and 14), and the unnamed port rules of 7
// forwards and 7 pinholes, which follow no schedule.
func rulesSnapshotPortRules() []map[string]any {
	return []map[string]any{
		{"description": "File Transfer", "id": 1, "name": "FTP", "ports": []any{map[string]any{"dest_port": "21", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 1, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "Web Server", "id": 2, "name": "HTTP", "ports": []any{map[string]any{"dest_port": "80", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 2, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "Secured Web Server", "id": 3, "name": "HTTPS", "ports": []any{map[string]any{"dest_port": "443", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 3, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "Messaging Server", "id": 4, "name": "IMAP", "ports": []any{map[string]any{"dest_port": "143", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 4, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "Layer Two Tunneling Protocol", "id": 5, "name": "L2TP", "ports": []any{map[string]any{"dest_port": "1701", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 5, "source_port": "", "source_type": 0, "type": 2}}, "used": 0},
		{"description": "ICMP Echo Request", "id": 6, "name": "Ping", "ports": []any{map[string]any{"dest_port": "", "dest_type": -1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "8/0", "field2": 0, "field3": 0, "id": 6, "source_port": "", "source_type": -1, "type": 3}}, "used": 0},
		{"description": "Incoming Mail", "id": 7, "name": "POP3", "ports": []any{map[string]any{"dest_port": "110", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 7, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "Outgoing Mail", "id": 8, "name": "SMTP", "ports": []any{map[string]any{"dest_port": "25", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 8, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "Simple Network Management Protocol", "id": 9, "name": "SNMP", "ports": []any{map[string]any{"dest_port": "161", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 9, "source_port": "", "source_type": 0, "type": 2}}, "used": 0},
		{"description": "Remote Connection", "id": 10, "name": "Telnet", "ports": []any{map[string]any{"dest_port": "23", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 10, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "Trivial File Transfer Protocol", "id": 11, "name": "TFTP", "ports": []any{map[string]any{"dest_port": "69", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 11, "source_port": "1024:65535", "source_type": 2, "type": 2}}, "used": 0},
		{"description": "Route Tracking Utility", "id": 12, "name": "Traceroute", "ports": []any{map[string]any{"dest_port": "33434:33523", "dest_type": 2, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 12, "source_port": "32769:65535", "source_type": 2, "type": 2}}, "used": 0},
		{"description": "", "id": 13, "name": "", "ports": []any{map[string]any{"dest_port": "636", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 13, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "", "id": 14, "name": "", "ports": []any{map[string]any{"dest_port": "636", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 14, "source_port": "", "source_type": 0, "type": 1}}, "used": 0},
		{"description": "", "id": 21, "name": "Pelican", "ports": []any{map[string]any{"dest_port": "45500:45599", "dest_type": 2, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 22, "source_port": "45500:45599", "source_type": 2, "type": 1}, map[string]any{"dest_port": "45500:45599", "dest_type": 2, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 23, "source_port": "45500:45599", "source_type": 2, "type": 2}}, "used": 0},
		{"description": "", "id": 23, "name": "", "ports": []any{map[string]any{"dest_port": "443", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 25, "source_port": "", "source_type": 0, "type": 8}}, "used": 1},
		{"description": "", "id": 25, "name": "", "ports": []any{map[string]any{"dest_port": "45500:45599", "dest_type": 2, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 27, "source_port": "", "source_type": 0, "type": 8}}, "used": 1},
		{"description": "", "id": 26, "name": "", "ports": []any{map[string]any{"dest_port": "8080", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 28, "source_port": "", "source_type": 0, "type": 1}}, "used": 1},
		{"description": "", "id": 27, "name": "", "ports": []any{map[string]any{"dest_port": "2022", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 29, "source_port": "", "source_type": 0, "type": 1}}, "used": 1},
		{"description": "", "id": 43, "name": "", "ports": []any{map[string]any{"dest_port": "37112", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 45, "source_port": "", "source_type": 0, "type": 2}}, "used": 1},
		{"description": "", "id": 45, "name": "", "ports": []any{map[string]any{"dest_port": "80", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 47, "source_port": "", "source_type": 0, "type": 1}}, "used": 1},
		{"description": "", "id": 47, "name": "", "ports": []any{map[string]any{"dest_port": "8080", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 49, "source_port": "", "source_type": 0, "type": 1}}, "used": 1},
		{"description": "", "id": 48, "name": "", "ports": []any{map[string]any{"dest_port": "2022", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 50, "source_port": "", "source_type": 0, "type": 1}}, "used": 1},
		{"description": "", "id": 49, "name": "", "ports": []any{map[string]any{"dest_port": "45510:45599", "dest_type": 2, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 51, "source_port": "", "source_type": 0, "type": 8}}, "used": 1},
		{"description": "", "id": 50, "name": "", "ports": []any{map[string]any{"dest_port": "443", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 52, "source_port": "", "source_type": 0, "type": 8}}, "used": 1},
		{"description": "", "id": 51, "name": "", "ports": []any{map[string]any{"dest_port": "80", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 53, "source_port": "", "source_type": 0, "type": 1}}, "used": 1},
		{"description": "", "id": 52, "name": "", "ports": []any{map[string]any{"dest_port": "37112", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 54, "source_port": "", "source_type": 0, "type": 2}}, "used": 1},
		{"description": "", "id": 53, "name": "", "ports": []any{map[string]any{"dest_port": "1337", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 55, "source_port": "", "source_type": 0, "type": 2}}, "used": 1},
		{"description": "", "id": 54, "name": "", "ports": []any{map[string]any{"dest_port": "1337", "dest_type": 1, "exdest_type": 0, "exsource_type": 0, "extype": 0, "field1": "", "field2": 0, "field3": 0, "id": 56, "source_port": "", "source_type": 0, "type": 2}}, "used": 1},
	}
}

func rulesSnapshotForwards() []map[string]any {
	return []map[string]any{
		{"enable": 1, "forward_port": 0, "id": 2, "name": "HTTP", "port_rule_id": 45, "privateIP": "192.168.1.10", "schedule_rule_id": 0, "snat_enable": -1, "snat_id": -1},
		{"enable": 1, "forward_port": 0, "id": 3, "name": "HTTPS", "port_rule_id": 23, "privateIP": "192.168.1.10", "schedule_rule_id": 0, "snat_enable": -1, "snat_id": -1},
		{"enable": 1, "forward_port": 0, "id": 4, "name": "Pelican", "port_rule_id": 25, "privateIP": "192.168.1.11", "schedule_rule_id": 0, "snat_enable": -1, "snat_id": -1},
		{"enable": 1, "forward_port": 0, "id": 5, "name": "", "port_rule_id": 26, "privateIP": "192.168.1.11", "schedule_rule_id": 0, "snat_enable": -1, "snat_id": -1},
		{"enable": 1, "forward_port": 0, "id": 6, "name": "", "port_rule_id": 27, "privateIP": "192.168.1.11", "schedule_rule_id": 0, "snat_enable": -1, "snat_id": -1},
		{"enable": 1, "forward_port": 0, "id": 7, "name": "Tailscale", "port_rule_id": 43, "privateIP": "192.168.1.12", "schedule_rule_id": 0, "snat_enable": -1, "snat_id": -1},
		{"enable": 1, "forward_port": 0, "id": 8, "name": "", "port_rule_id": 53, "privateIP": "192.168.1.13", "schedule_rule_id": 0, "snat_enable": -1, "snat_id": -1},
	}
}

func rulesSnapshotPinholes() []map[string]any {
	return []map[string]any{
		{"id": 6, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0010", "port_rule_id": 47, "schedule_rule_id": 0},
		{"id": 7, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0010", "port_rule_id": 48, "schedule_rule_id": 0},
		{"id": 8, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0010", "port_rule_id": 49, "schedule_rule_id": 0},
		{"id": 9, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0011", "port_rule_id": 50, "schedule_rule_id": 0},
		{"id": 10, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0011", "port_rule_id": 51, "schedule_rule_id": 0},
		{"id": 11, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0012", "port_rule_id": 52, "schedule_rule_id": 0},
		{"id": 12, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:0db8:0000:0000:0000:0000:0000:0013", "port_rule_id": 54, "schedule_rule_id": 0},
	}
}

func rulesSnapshotFake() *rulesFake {
	f := newRulesFake()
	defer f.r.Lock()()
	f.r.Tables["portrule"] = rulesSnapshotPortRules()
	f.r.Tables["forwardrule"] = rulesSnapshotForwards()
	f.r.Tables["pinholerule"] = rulesSnapshotPinholes()
	return f
}

const rulesSnapshotFactory = `
  factory_services = {
    FTP        = { description = "File Transfer", ports = [{ protocol = "tcp", destination_ports = "21" }] }
    HTTP       = { description = "Web Server", ports = [{ protocol = "tcp", destination_ports = "80" }] }
    HTTPS      = { description = "Secured Web Server", ports = [{ protocol = "tcp", destination_ports = "443" }] }
    IMAP       = { description = "Messaging Server", ports = [{ protocol = "tcp", destination_ports = "143" }] }
    L2TP       = { description = "Layer Two Tunneling Protocol", ports = [{ protocol = "udp", destination_ports = "1701" }] }
    Ping       = { description = "ICMP Echo Request", ports = [{ protocol = "icmp", icmp_type = 8, icmp_code = 0 }] }
    POP3       = { description = "Incoming Mail", ports = [{ protocol = "tcp", destination_ports = "110" }] }
    SMTP       = { description = "Outgoing Mail", ports = [{ protocol = "tcp", destination_ports = "25" }] }
    SNMP       = { description = "Simple Network Management Protocol", ports = [{ protocol = "udp", destination_ports = "161" }] }
    Telnet     = { description = "Remote Connection", ports = [{ protocol = "tcp", destination_ports = "23" }] }
    TFTP       = { description = "Trivial File Transfer Protocol", ports = [{ protocol = "udp", source_ports = "1024-65535", destination_ports = "69" }] }
    Traceroute = { description = "Route Tracking Utility", ports = [{ protocol = "udp", source_ports = "32769-65535", destination_ports = "33434-33523" }] }
  }`

// rulesSnapshotProviders names the provider's source, which an import step's
// fresh working directory isn't given otherwise.
const rulesSnapshotProviders = `
terraform {
  required_providers {
    cr1000 = { source = "registry.opentofu.org/regulad/cr1000" }
  }
}
`

// TestRulesSnapshotImport imports each rule table from the snapshot's rows
// with the configuration that writes them out, and expects an empty plan.
func TestRulesSnapshotImport(t *testing.T) {
	configs := map[string]string{
		"cr1000_services":              svcAdopted,
		"cr1000_services_with_factory": strings.Replace(svcAdopted, "services = {", rulesSnapshotFactory+"\n  services = {", 1),
		"cr1000_port_forwards": `resource "cr1000_port_forwards" "this" {
  rules = [
    { name = "HTTP", protocol = "tcp", ports = ["80"], internal_address = "192.168.1.10" },
    { name = "HTTPS", protocol = "both", ports = ["443"], internal_address = "192.168.1.10" },
    { name = "Pelican", protocol = "both", ports = ["45500-45599"], internal_address = "192.168.1.11" },
    { protocol = "tcp", ports = ["8080"], internal_address = "192.168.1.11" },
    { protocol = "tcp", ports = ["2022"], internal_address = "192.168.1.11" },
    { name = "Tailscale", protocol = "udp", ports = ["37112"], internal_address = "192.168.1.12" },
    { protocol = "udp", ports = ["1337"], internal_address = "192.168.1.13" },
  ]
}`,
		"cr1000_pinholes": `resource "cr1000_pinholes" "this" {
  rules = [
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0010", protocol = "tcp", ports = ["8080"] },
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0010", protocol = "tcp", ports = ["2022"] },
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0010", protocol = "both", ports = ["45510-45599"] },
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0011", protocol = "both", ports = ["443"] },
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0011", protocol = "tcp", ports = ["80"] },
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0012", protocol = "udp", ports = ["37112"] },
    { internal_address = "2001:0db8:0000:0000:0000:0000:0000:0013", protocol = "udp", ports = ["1337"] },
  ]
}`,
		"cr1000_port_triggers": `resource "cr1000_port_triggers" "this" {
  rules = []
}`,
		"cr1000_static_nat": `resource "cr1000_static_nat" "this" {
  rules = []
}`,
	}
	for name, config := range configs {
		t.Run(name, func(t *testing.T) {
			f := rulesSnapshotFake()
			address := strings.TrimSuffix(name, "_with_factory") + ".this"
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: withFakeRouter(t, f.r),
				Steps: []resource.TestStep{{
					Config:          rulesSnapshotProviders + fakeConfig + config,
					ResourceName:    address,
					ImportState:     true,
					ImportStateKind: resource.ImportBlockWithID,
					ImportStateId:   "cr1000",
				}},
			})
			if n := rulesDBCount(f.r); n != 0 {
				t.Errorf("the import sent %d requests", n)
			}
		})
	}
}
