// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// What the rule tables of Port Forwarding, IPv6 Pinholes, Port Triggering,
// Static NAT and Port Forwarding Rules share: the named and unnamed port rules
// (portrules, which every one of their data pages carries), their port items,
// schedule names, and the pairing of planned rows with the router's.

// The data pages, cgi_<page>.js.
const (
	portRulePage    = "port_rule"
	portForwardPage = "firewall_port_forward"
	pinholesPage    = "firewall_pinholes"
	portTriggerPage = "firewall_port_trigger"
	staticNATPage   = "firewall_static_nat"
	// rulesACLPage is Access Control's page, read only to name what uses a
	// service.
	rulesACLPage = "firewall_access_control"
)

// rulesProtocols are the port item types, as the interface numbers them
// (firewall spec 1.5; Port Forwarding's {tcp:1,udp:2,gre:4,esp:5,ah:6,both:8}
// at 156.cf19b8de.js@37857), not as verizon_router_client numbers them, whose
// 6 and 17 are AH and nothing here (spec 1.7).
var rulesProtocols = map[string]int{"tcp": 1, "udp": 2, "icmp": 3, "gre": 4, "esp": 5, "ah": 6, "other": 7, "both": 8}

// rulesProtocolName is the attribute value for a stored type; a type the
// interface doesn't name reads as its number.
func rulesProtocolName(t rulesScalar) string {
	n, ok := t.int()
	if ok {
		for name, v := range rulesProtocols {
			if int64(v) == n {
				return name
			}
		}
	}
	return string(t)
}

// rulesScalar is a value the router writes as a number in some rows and a
// string in others, such as enable, forward_port and the ids, kept as its
// text.
type rulesScalar string

func (s *rulesScalar) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if string(b) == "null" {
		*s = ""
		return nil
	}
	var str string
	if err := json.Unmarshal(b, &str); err == nil {
		*s = rulesScalar(str)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("expected a number or a string, got %s", b)
	}
	*s = rulesScalar(n.String())
	return nil
}

// int is the value as a number, and whether it is one.
func (s rulesScalar) int() (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimSpace(string(s)), 10, 64)
	return n, err == nil
}

// num is the value to send where the interface sends a number, such as a
// row's id: a JSON number when it is one, else the text.
func (s rulesScalar) num() any {
	if n, ok := s.int(); ok {
		return json.Number(strconv.FormatInt(n, 10))
	}
	return string(s)
}

// on reads enable, which the router keeps as 1 or "1".
func (s rulesScalar) on() bool { return strings.TrimSpace(string(s)) == "1" }

// rulesFlag is a box's value as the rule pages send it, "1" or "0".
func rulesFlag(on bool) string { return map[bool]string{true: "1", false: "0"}[on] }

// svcItem is one port item of a port rule (spec 1.5), with the object as the
// router sent it, which an update of an unchanged item sends back.
type svcItem struct {
	ID         rulesScalar `json:"id"`
	Type       rulesScalar `json:"type"`
	SourceType rulesScalar `json:"source_type"`
	SourcePort rulesScalar `json:"source_port"`
	DestType   rulesScalar `json:"dest_type"`
	DestPort   rulesScalar `json:"dest_port"`
	Field1     rulesScalar `json:"field1"`
	Field2     rulesScalar `json:"field2"`
	Field3     rulesScalar `json:"field3"`
	raw        map[string]any
}

func (it *svcItem) UnmarshalJSON(b []byte) error {
	type plain svcItem
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*it = svcItem(p)
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(&it.raw)
}

// svcRow is a port rule: a service when named, else one Port Forwarding,
// Pinholes or Static NAT made from typed ports.
type svcRow struct {
	ID          rulesScalar `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Used        rulesScalar `json:"used"`
	Ports       []svcItem   `json:"ports"`
}

// svcTable is a page's portrules ROD.
type svcTable struct {
	rows   []svcRow
	byID   map[string]*svcRow
	byName map[string]*svcRow // the named ones
}

// rulesReadPortRules reads the port rules from page, whose ROD portrules is
// {"portrules": [...]}.
func rulesReadPortRules(p pages, page string) (*svcTable, error) {
	var table struct {
		Rules []svcRow `json:"portrules"`
	}
	if err := p.rod(page, "portrules", &table); err != nil {
		return nil, err
	}
	t := &svcTable{rows: table.Rules, byID: map[string]*svcRow{}, byName: map[string]*svcRow{}}
	for i := range t.rows {
		r := &t.rows[i]
		t.byID[string(r.ID)] = r
		if r.Name == "" {
			continue
		}
		if _, dup := t.byName[r.Name]; dup {
			return nil, fmt.Errorf("the router has two services named %q", r.Name)
		}
		t.byName[r.Name] = r
	}
	return t, nil
}

// serviceID is the id of the service named name, for a rule that uses it.
func (t *svcTable) serviceID(name string) (rulesScalar, error) {
	if r, ok := t.byName[name]; ok {
		return r.ID, nil
	}
	return "", fmt.Errorf("the router has no service named %q (Security & Firewall > Port Forwarding Rules lists them)", name)
}

// rulesPort is a port item's meaning: the unit services, forwards and
// pinholes compare items by.
type rulesPort struct {
	Protocol           string
	Source, Dest       string // "" for any, else "80" or "1000-2000"
	ICMPType, ICMPCode int64
	Number             int64
	hasICMP, hasNum    bool
}

// rulesPortText is a stored port as the attributes write it: "" for any
// (the editor's "(none)" included), and a range's colon as a hyphen.
func rulesPortText(stored rulesScalar) string {
	s := strings.TrimSpace(string(stored))
	if s == "(none)" {
		return ""
	}
	return strings.ReplaceAll(s, ":", "-")
}

// rulesStoredPort is a port's text as the router stores it, and its type: 1
// for one port, 2 for a range.
func rulesStoredPort(text string) (string, int) {
	if strings.Contains(text, "-") {
		return strings.ReplaceAll(text, "-", ":"), 2
	}
	return text, 1
}

// port reads an item's meaning.
func (it svcItem) port() rulesPort {
	p := rulesPort{Protocol: rulesProtocolName(it.Type)}
	switch p.Protocol {
	case "tcp", "udp", "both":
		if n, _ := it.SourceType.int(); n != 0 {
			p.Source = rulesPortText(it.SourcePort)
		}
		if n, _ := it.DestType.int(); n != 0 {
			p.Dest = rulesPortText(it.DestPort)
		}
	case "icmp":
		switch f := strings.TrimSpace(string(it.Field1)); {
		case f == "-1":
			p.ICMPType, _ = it.Field2.int()
			p.ICMPCode, _ = it.Field3.int()
			p.hasICMP = true
		case strings.Contains(f, "/"):
			tc := strings.SplitN(f, "/", 2)
			t, err1 := strconv.ParseInt(tc[0], 10, 64)
			c, err2 := strconv.ParseInt(tc[1], 10, 64)
			if err1 == nil && err2 == nil {
				p.ICMPType, p.ICMPCode, p.hasICMP = t, c, true
			}
		}
	case "other":
		p.Number, p.hasNum = it.Field1.int()
	}
	return p
}

// rulesICMPMessages are the ICMP messages the Port Rules editor offers by
// name (7054.6d061654.js@6479), stored as "<type>/<code>"; any other type
// and code is stored as "-1" with field2 and field3.
var rulesICMPMessages = map[string]bool{
	"0/0": true, "3/0": true, "3/1": true, "3/2": true, "3/3": true, "3/6": true,
	"3/7": true, "5/0": true, "5/1": true, "8/0": true,
}

// rulesSpec is what a forward or pinhole forwards: a named service, or a
// protocol and destination ports on an unnamed port rule.
type rulesSpec struct {
	Service  string
	Protocol string
	Ports    []string
}

// spec reads what port rule id holds. A rule the router no longer has reads
// as a service named "#<id>".
func (t *svcTable) spec(id rulesScalar) rulesSpec {
	r, ok := t.byID[string(id)]
	if !ok {
		return rulesSpec{Service: "#" + string(id)}
	}
	if r.Name != "" {
		return rulesSpec{Service: r.Name}
	}
	var s rulesSpec
	for i, it := range r.Ports {
		if i == 0 {
			// As the pages read it: the first item's protocol
			// (getPortRuleProtocol(...)[0]).
			s.Protocol = rulesProtocolName(it.Type)
		}
		if d := rulesPortText(it.DestPort); d != "" {
			s.Ports = append(s.Ports, d)
		}
	}
	s.Ports = rulesSortPorts(s.Ports)
	return s
}

// key is the spec as one comparable string.
func (s rulesSpec) key() string {
	if s.Service != "" {
		return "service:" + s.Service
	}
	return s.Protocol + ":" + strings.Join(s.Ports, ",")
}

// rulesCustomItems are a forward's or pinhole's typed ports as the pages send
// them: one item per port, {type, source_type 0, source_port "", dest_type 1
// or 2, dest_port "p" or "a:b"}; for GRE, ESP and AH one item with no port.
func rulesCustomItems(protocol string, ports []string) []map[string]any {
	t := rulesProtocols[protocol]
	if len(ports) == 0 {
		return []map[string]any{{"type": t, "source_type": 0, "source_port": "", "dest_type": 1, "dest_port": ""}}
	}
	items := make([]map[string]any, 0, len(ports))
	for _, p := range rulesSortPorts(ports) {
		stored, dt := rulesStoredPort(p)
		items = append(items, map[string]any{"type": t, "source_type": 0, "source_port": "", "dest_type": dt, "dest_port": stored})
	}
	return items
}

// rulesPortBounds parses "p" or "a-b".
func rulesPortBounds(text string) (lo, hi int, ok bool) {
	parts := strings.SplitN(text, "-", 2)
	a, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, false
	}
	b := a
	if len(parts) == 2 {
		if b, err = strconv.Atoi(parts[1]); err != nil {
			return 0, 0, false
		}
	}
	return a, b, true
}

// rulesSortPorts orders ports by their first port, as numbers.
func rulesSortPorts(ports []string) []string {
	out := append([]string(nil), ports...)
	sort.SliceStable(out, func(i, j int) bool {
		a, _, _ := rulesPortBounds(out[i])
		b, _, _ := rulesPortBounds(out[j])
		if a != b {
			return a < b
		}
		return out[i] < out[j]
	})
	return out
}

// rulesOverlap reports whether two lists of ports share a port.
func rulesOverlap(a, b []string) bool {
	for _, x := range a {
		aFrom, aTo, ok1 := rulesPortBounds(x)
		for _, y := range b {
			bFrom, bTo, ok2 := rulesPortBounds(y)
			if ok1 && ok2 && aFrom <= bTo && bFrom <= aTo {
				return true
			}
		}
	}
	return false
}

// rulesProtocolsMeet reports whether two protocols of the forward and
// trigger pages share traffic: equal, or either is both.
func rulesProtocolsMeet(a, b string) bool { return a == b || a == "both" || b == "both" }

var rulesPortPattern = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?$`)

// rulesPortValidator checks a port as the pages' validators do: "p" or "a-b"
// (^\d{1,5}-\d{1,5}$|^\d{1,5}$), each from 1 to 65535, a range's end after
// its start, or not before it with equalRange.
type rulesPortValidator struct{ equalRange bool }

func (v rulesPortValidator) Description(context.Context) string {
	if v.equalRange {
		return `must be a port, "p", or a range, "a-b", from 1 to 65535 with a <= b`
	}
	return `must be a port, "p", or a range, "a-b", from 1 to 65535 with a < b`
}

func (v rulesPortValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v rulesPortValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if err := rulesCheckPort(req.ConfigValue.ValueString(), v.equalRange); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid port", err.Error())
	}
}

func rulesCheckPort(text string, equalRange bool) error {
	if !rulesPortPattern.MatchString(text) {
		return fmt.Errorf(`%q is not a port, "p", or a range, "a-b"`, text)
	}
	lo, hi, _ := rulesPortBounds(text)
	if lo < 1 || lo > 65535 || hi < 1 || hi > 65535 {
		return fmt.Errorf("%q: ports run from 1 to 65535", text)
	}
	if strings.Contains(text, "-") && (hi < lo || (hi == lo && !equalRange)) {
		return fmt.Errorf("%q: a range's end must be after its start", text)
	}
	return nil
}

// rulesReservedPorts are the ports the router keeps for itself (reservePort,
// [4577, 4567] on TCP), which the pages refuse.
var rulesReservedPorts = []int{4567, 4577}

// rulesSchedules resolves schedule rule names, from a page's schedulerules.
type rulesSchedules struct {
	byName map[string]string
	byID   map[string]string
}

func rulesReadSchedules(p pages, page string) (rulesSchedules, error) {
	rows, err := readScheduleRows(p, page)
	if err != nil {
		return rulesSchedules{}, err
	}
	s := rulesSchedules{byName: map[string]string{}, byID: map[string]string{}}
	for name, r := range rows {
		s.byName[name] = r.ID.String()
		s.byID[r.ID.String()] = name
	}
	return s, nil
}

// name reads schedule_rule_id: null for 0, Always; "#<id>" for a rule the
// router no longer has.
func (s rulesSchedules) name(id rulesScalar) types.String {
	n, ok := id.int()
	if string(id) == "" || (ok && n == 0) {
		return types.StringNull()
	}
	if name, ok := s.byID[strconv.FormatInt(n, 10)]; ok {
		return types.StringValue(name)
	}
	return types.StringValue("#" + string(id))
}

// id is the schedule_rule_id for a planned schedule: "0" for null, Always.
func (s rulesSchedules) id(name types.String) (string, error) {
	if name.IsNull() || name.IsUnknown() {
		return "0", nil
	}
	if id, ok := s.byName[name.ValueString()]; ok {
		return id, nil
	}
	return "", fmt.Errorf("the router has no schedule rule named %q (Security & Firewall > Scheduler Rules lists them)", name.ValueString())
}

// rulesScheduleText is a schedule for comparing: "" for Always.
func rulesScheduleText(name types.String) string {
	if name.IsNull() || name.IsUnknown() {
		return ""
	}
	return name.ValueString()
}

// rulesPair matches planned rows to the router's rows, pass by pass: each
// pass pairs every unmatched planned row, in order, with the first unmatched
// router row it accepts. What is left over is created and deleted.
func rulesPair(planned, rows int, passes ...func(i, j int) bool) (pairs [][2]int, creates, deletes []int) {
	usedPlan, usedRow := make([]bool, planned), make([]bool, rows)
	for _, accept := range passes {
		for i := range planned {
			if usedPlan[i] {
				continue
			}
			for j := range rows {
				if !usedRow[j] && accept(i, j) {
					usedPlan[i], usedRow[j] = true, true
					pairs = append(pairs, [2]int{i, j})
					break
				}
			}
		}
	}
	for i, u := range usedPlan {
		if !u {
			creates = append(creates, i)
		}
	}
	for j, u := range usedRow {
		if !u {
			deletes = append(deletes, j)
		}
	}
	return pairs, creates, deletes
}

// rulesEdit is a batch table's request: {"type":"edit","to":to,"body":items}.
func rulesEdit(to string, items []map[string]any) map[string]any {
	return map[string]any{"type": "edit", "to": to, "body": items}
}

// rulesSetStrings reads a set of strings; null reads as none.
func rulesSetStrings(s types.Set) []string {
	if s.IsNull() || s.IsUnknown() {
		return nil
	}
	var out []string
	for _, e := range s.Elements() {
		if v, ok := e.(types.String); ok && !v.IsNull() && !v.IsUnknown() {
			out = append(out, v.ValueString())
		}
	}
	return out
}

// rulesStringSet is a set of strings, null when empty, as the rule
// resources read an absent list.
func rulesStringSet(values []string) types.Set {
	if len(values) == 0 {
		return types.SetNull(types.StringType)
	}
	elems := make([]attr.Value, len(values))
	for i, v := range values {
		elems[i] = types.StringValue(v)
	}
	return types.SetValueMust(types.StringType, elems)
}

// rulesNullable is a string attribute that reads "" as null.
func rulesNullable(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

// rulesIPv4 parses an IPv4 address as the forward and static NAT pages accept
// it.
func rulesIPv4(text string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(text)
	if err != nil || !a.Is4() {
		return netip.Addr{}, false
	}
	return a, true
}

// rulesIPv6 reports whether text is an IPv6 address, as validIPv6Addr
// accepts one.
func rulesIPv6(text string) bool {
	a, err := netip.ParseAddr(text)
	return err == nil && a.Is6() && a.Zone() == ""
}

// rulesSameAddr reports whether two addresses are the same address, however
// written; text that isn't an address compares case-insensitively.
func rulesSameAddr(a, b string) bool {
	x, err1 := netip.ParseAddr(a)
	y, err2 := netip.ParseAddr(b)
	if err1 == nil && err2 == nil {
		return x == y
	}
	return strings.EqualFold(a, b)
}

// rulesKeepText returns the first of prior that is the same address as got,
// so that an address the configuration writes in another form (compressed,
// or in capitals) reads as written; else got.
func rulesKeepText(got string, prior []string) string {
	for _, p := range prior {
		if p != got && rulesSameAddr(p, got) {
			return p
		}
	}
	return got
}

// rulesAddrValidator checks an address as the pages' validators do: IPv4,
// or IPv6 with v6, and none of refuse.
type rulesAddrValidator struct {
	v6     bool
	refuse []string
}

func (v rulesAddrValidator) Description(context.Context) string {
	d := "must be an IPv4 address"
	if v.v6 {
		d = "must be an IPv6 address"
	}
	if len(v.refuse) > 0 {
		d += ", other than " + strings.Join(v.refuse, ", ")
	}
	return d
}

func (v rulesAddrValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v rulesAddrValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	text := req.ConfigValue.ValueString()
	ok := false
	if v.v6 {
		ok = rulesIPv6(text)
	} else {
		_, ok = rulesIPv4(text)
	}
	for _, r := range v.refuse {
		if ok && rulesSameAddr(r, text) {
			ok = false
		}
	}
	if !ok {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid address", fmt.Sprintf("%q %s.", text, v.Description(ctx)))
	}
}
