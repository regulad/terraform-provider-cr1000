// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/mapvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/mapplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Port Forwarding Rules (Security & Firewall > Port Forwarding Rules: the
// list in chunk 2611, create and edit in chunk 7054) edits the named port
// rules, which the interface calls services, from cgi_port_rule.js's ROD
// portrules.portrules, each {id, name, description, used, ports: [items]}
// (firewall spec 1.5 and 2.7). It writes db.cgi's table portrule one rule per
// request, waiting 1 s after each (subDBForm's wait:1): create {name,
// description, ports} with items as ApplyPort builds them (7054@14181),
// update the whole loaded rule with its id, its kept items edited in place
// by id, a removed item as {id} alone and new items without one
// (remove_port, 7054@18778), and delete {id} (2611@4949), which the page
// refuses while used isn't 0.
//
// Unnamed port rules are the ones Port Forwarding, Pinholes and Static NAT
// make from typed ports. The list hides them (2611@2409), and so does this
// resource: it never reads, changes or deletes one.
//
// The twelve services every router comes with are ordinary rows: the page
// edits and removes them like any other (spec 2.7). This resource keeps them
// in factory_services, which is left as the router has it until it is set.
//
// To name what still uses a service it would delete, the resource also reads
// the pages whose rules refer to services: Port Forwarding's, IPv6
// Pinholes', Static NAT's and Access Control's.

// svcFactoryNames are the services of a router's factory configuration,
// ids 1 to 12 on the CR1000B snapshot.
var svcFactoryNames = []string{"FTP", "HTTP", "HTTPS", "IMAP", "L2TP", "Ping", "POP3", "SMTP", "SNMP", "Telnet", "TFTP", "Traceroute"}

func svcIsFactory(name string) bool {
	for _, n := range svcFactoryNames {
		if n == name {
			return true
		}
	}
	return false
}

// svcNamePattern is valid_port_service's name rule (7054@20350).
var svcNamePattern = regexp.MustCompile(`(?i)^[0-9A-Z!\-_]+$`)

// svcProtocols are a service item's protocols: the editor's TCP to Other
// (7054@2625), and both, which the router stores (type 8) though the editor
// can't make it.
var svcProtocols = []string{"tcp", "udp", "both", "icmp", "gre", "esp", "ah", "other"}

var svcPortType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"protocol":          types.StringType,
	"source_ports":      types.StringType,
	"destination_ports": types.StringType,
	"icmp_type":         types.Int64Type,
	"icmp_code":         types.Int64Type,
	"protocol_number":   types.Int64Type,
}}

var svcType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"description": types.StringType,
	"ports":       types.SetType{ElemType: svcPortType},
}}

type servicesModel struct {
	ID              types.String `tfsdk:"id"`
	Services        types.Map    `tfsdk:"services"`
	FactoryServices types.Map    `tfsdk:"factory_services"`
}

type svcModel struct {
	Description types.String `tfsdk:"description"`
	Ports       types.Set    `tfsdk:"ports"`
}

type svcPortModel struct {
	Protocol         types.String `tfsdk:"protocol"`
	SourcePorts      types.String `tfsdk:"source_ports"`
	DestinationPorts types.String `tfsdk:"destination_ports"`
	ICMPType         types.Int64  `tfsdk:"icmp_type"`
	ICMPCode         types.Int64  `tfsdk:"icmp_code"`
	ProtocolNumber   types.Int64  `tfsdk:"protocol_number"`
}

// svcNested is a service's attributes, the same in both maps.
func svcNested() schema.NestedAttributeObject {
	return schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
		"description": schema.StringAttribute{
			MarkdownDescription: "The service's description (`description`), shown beside its name; empty by default. " +
				"The page trims it, so it can't start or end with a space.",
			Optional: true,
			Computed: true,
			Default:  stringdefault.StaticString(""),
			Validators: []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`^(\S(.*\S)?)?$`),
				"can't start or end with a space")},
		},
		"ports": schema.SetNestedAttribute{
			MarkdownDescription: "The service's port items (`ports`): at least one.",
			Required:            true,
			Validators:          []validator.Set{setvalidator.SizeAtLeast(1)},
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"protocol": schema.StringAttribute{
					MarkdownDescription: "The protocol (`type`): " + quoted(svcProtocols) + ". `other` is any IP " +
						"protocol by number; `both` is TCP and UDP, which the router stores, but the page's editor can't make.",
					Required:   true,
					Validators: []validator.String{stringvalidator.OneOf(svcProtocols...)},
				},
				"source_ports": schema.StringAttribute{
					MarkdownDescription: "For `tcp`, `udp` and `both`: the source port (`source_port`), `\"p\"`, or a range, " +
						"`\"a-b\"`; unset for any.",
					Optional:   true,
					Validators: []validator.String{rulesPortValidator{equalRange: true}},
				},
				"destination_ports": schema.StringAttribute{
					MarkdownDescription: "For `tcp`, `udp` and `both`: the destination port (`dest_port`), `\"p\"`, or a range, " +
						"`\"a-b\"`; unset for any. The source and the destination can't both be any (or `1-65535`), and a single " +
						"destination port can't be 4567 or 4577, which the router keeps for itself.",
					Optional:   true,
					Validators: []validator.String{rulesPortValidator{equalRange: true}},
				},
				"icmp_type": schema.Int64Attribute{
					MarkdownDescription: "For `icmp`: the message's type, 0 to 255. The page names 0/0 Echo Reply, 3/0 to 3/3 " +
						"and 3/6 to 3/7 the Destination Unreachable messages, 5/0 and 5/1 the Redirect messages and 8/0 Echo Request, stored as " +
						"`field1` `\"<type>/<code>\"`; any other is stored as `field1` `-1` with `field2` and `field3`.",
					Optional:   true,
					Validators: []validator.Int64{int64validator.Between(0, 255)},
				},
				"icmp_code": schema.Int64Attribute{
					MarkdownDescription: "For `icmp`: the message's code, 0 to 255.",
					Optional:            true,
					Validators:          []validator.Int64{int64validator.Between(0, 255)},
				},
				"protocol_number": schema.Int64Attribute{
					MarkdownDescription: "For `other`: the IP protocol's number (`field1`), 0 to 255.",
					Optional:            true,
					Validators:          []validator.Int64{int64validator.Between(0, 255)},
				},
			}},
		},
	}}
}

// NewServicesResource returns `cr1000_services`.
func NewServicesResource() resource.Resource {
	return &singleton[servicesModel]{
		name:  "services",
		what:  "the services",
		pages: []string{portRulePage, portForwardPage, pinholesPage, staticNATPage, rulesACLPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's services, the named port rules Security & Firewall > Port Forwarding Rules " +
				"lists, which port forwards, pinholes, static NAT and access control name. `services` holds every one " +
				"but the twelve a router comes with (" + quoted(svcFactoryNames) + "), so that a service it doesn't " +
				"name is deleted, and `services = {}` keeps the router without any of its own. Those twelve are in " +
				"`factory_services`: unset, they are left as the router has them; set, it holds exactly those of them " +
				"that are to exist, as declared, so that `factory_services = {}` deletes all twelve. The router also " +
				"keeps unnamed port rules, which port forwarding, pinholes and static NAT make from typed ports; this " +
				"resource never reads or changes them. A service still in use (the router's `used` count) is never " +
				"deleted: applying fails, naming what uses it. The router has one table: creating this resource " +
				"adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"services": schema.MapNestedAttribute{
					MarkdownDescription: "The services (`portrules`) but the factory twelve, by name (`name`): letters, digits, " +
						"`!`, `-` and `_`, unique, as the page requires.",
					Required: true,
					Validators: []validator.Map{mapvalidator.KeysAre(
						stringvalidator.RegexMatches(svcNamePattern, "must hold only letters, digits, !, - and _"),
						stringvalidator.NoneOf(svcFactoryNames...),
					)},
					NestedObject: svcNested(),
				},
				"factory_services": schema.MapNestedAttribute{
					MarkdownDescription: "Those of the services a router comes with (" + quoted(svcFactoryNames) + ") that " +
						"are to exist, by name. Unset, they are left as the router has them; set, a factory service it " +
						"doesn't name is deleted.",
					Optional: true,
					Computed: true,
					Validators: []validator.Map{mapvalidator.KeysAre(
						stringvalidator.OneOf(svcFactoryNames...),
					)},
					PlanModifiers: []planmodifier.Map{mapplanmodifier.UseStateForUnknown()},
					NestedObject:  svcNested(),
				},
			},
		},
		validate: func(config *servicesModel, diags *diag.Diagnostics) {
			svcValidate("services", config.Services, diags)
			svcValidate("factory_services", config.FactoryServices, diags)
		},
		read: func(p pages, prior *servicesModel) (*servicesModel, error) {
			t, err := rulesReadPortRules(p, portRulePage)
			if err != nil {
				return nil, err
			}
			own, factory := map[string]attr.Value{}, map[string]attr.Value{}
			for _, row := range t.rows {
				if row.Name == "" {
					continue
				}
				if svcIsFactory(row.Name) {
					factory[row.Name] = svcObject(row)
				} else {
					own[row.Name] = svcObject(row)
				}
			}
			return &servicesModel{
				ID:              keepID(prior.ID),
				Services:        types.MapValueMust(svcType, own),
				FactoryServices: types.MapValueMust(svcType, factory),
			}, nil
		},
		writes: func(p pages, plan, _, _ *servicesModel) ([]client.Write, error) {
			t, err := rulesReadPortRules(p, portRulePage)
			if err != nil {
				return nil, err
			}
			want, err := svcPlanned(plan.Services)
			if err != nil {
				return nil, err
			}
			manageFactory := !plan.FactoryServices.IsNull() && !plan.FactoryServices.IsUnknown()
			if manageFactory {
				factory, err := svcPlanned(plan.FactoryServices)
				if err != nil {
					return nil, err
				}
				for name, s := range factory {
					want[name] = s
				}
			}
			var creates, updates, deletes []client.Write
			for _, name := range sortedNames(want) {
				s := want[name]
				row, ok := t.byName[name]
				switch {
				case !ok:
					creates = append(creates, client.Write{DB: dbRequest("create", "portrule", map[string]any{
						"name": name, "description": s.description, "ports": svcNewItems(s.ports),
					}), Wait: time.Second})
				case !svcSame(*row, s):
					updates = append(updates, client.Write{DB: dbRequest("update", "portrule", map[string]any{
						"id": row.ID.num(), "name": name, "description": s.description, "used": row.Used.num(),
						"ports": svcEditItems(row.Ports, s.ports),
					}), Wait: time.Second})
				}
			}
			var refused []string
			for _, name := range sortedNames(t.byName) {
				row := t.byName[name]
				if _, ok := want[name]; ok || (svcIsFactory(name) && !manageFactory) {
					continue
				}
				if n, _ := row.Used.int(); n != 0 {
					refused = append(refused, svcRefusal(p, *row, n))
					continue
				}
				deletes = append(deletes, client.Write{DB: dbRequest("delete", "portrule", map[string]any{"id": row.ID.num()}), Wait: time.Second})
			}
			if len(refused) > 0 {
				return nil, fmt.Errorf("the plan deletes services still in use, which the page refuses "+
					"(\"Protocol is in use\"); change what uses them first:\n%s", strings.Join(refused, "\n"))
			}
			return append(append(creates, updates...), deletes...), nil
		},
	}
}

// svcValidate checks each configured service's items as the editor's
// valid_portocol does (7054@21784), past what the attributes' own
// validators check.
func svcValidate(attrName string, m types.Map, diags *diag.Diagnostics) {
	if m.IsNull() || m.IsUnknown() {
		return
	}
	for name, v := range m.Elements() {
		obj, ok := v.(types.Object)
		if !ok || obj.IsNull() || obj.IsUnknown() {
			continue
		}
		var s svcModel
		if d := obj.As(context.Background(), &s, svcObjectOptions); d.HasError() || s.Ports.IsUnknown() || s.Ports.IsNull() {
			continue
		}
		at := path.Root(attrName).AtMapKey(name).AtName("ports")
		for _, e := range s.Ports.Elements() {
			po, ok := e.(types.Object)
			if !ok || po.IsUnknown() {
				continue
			}
			var item svcPortModel
			if d := po.As(context.Background(), &item, svcObjectOptions); d.HasError() {
				continue
			}
			if msg := svcCheckItem(item); msg != "" {
				diags.AddAttributeError(at, "Invalid service port", fmt.Sprintf("Service %q: %s", name, msg))
			}
		}
	}
}

// svcCheckItem returns why the editor would refuse item, or "".
func svcCheckItem(item svcPortModel) string {
	if item.Protocol.IsUnknown() || item.SourcePorts.IsUnknown() || item.DestinationPorts.IsUnknown() ||
		item.ICMPType.IsUnknown() || item.ICMPCode.IsUnknown() || item.ProtocolNumber.IsUnknown() {
		return ""
	}
	proto := item.Protocol.ValueString()
	ports := !item.SourcePorts.IsNull() || !item.DestinationPorts.IsNull()
	icmp := !item.ICMPType.IsNull() || !item.ICMPCode.IsNull()
	number := !item.ProtocolNumber.IsNull()
	switch proto {
	case "tcp", "udp", "both":
		if icmp || number {
			return proto + " takes source_ports and destination_ports only"
		}
		full := func(v types.String) bool { return v.IsNull() || v.ValueString() == "1-65535" }
		if full(item.SourcePorts) && full(item.DestinationPorts) {
			return `a port item can't be any to any (or "1-65535" to "1-65535")`
		}
		if d := item.DestinationPorts.ValueString(); d == "4567" || d == "4577" {
			return "port " + d + " can't be blocked: the router keeps it for itself"
		}
	case "icmp":
		if ports || number {
			return "icmp takes icmp_type and icmp_code only"
		}
		if item.ICMPType.IsNull() || item.ICMPCode.IsNull() {
			return "icmp needs icmp_type and icmp_code"
		}
	case "other":
		if ports || icmp {
			return "other takes protocol_number only"
		}
		if item.ProtocolNumber.IsNull() {
			return "other needs protocol_number"
		}
	default:
		if ports || icmp || number {
			return proto + " takes no ports, ICMP message or protocol number"
		}
	}
	return ""
}

var svcObjectOptions = basetypes.ObjectAsOptions{}

// svcObject is a router row as the resource holds it.
func svcObject(row svcRow) types.Object {
	var items []attr.Value
	seen := map[rulesPort]bool{}
	for _, it := range row.Ports {
		p := it.port()
		if seen[p] {
			continue
		}
		seen[p] = true
		items = append(items, svcPortValue(p))
	}
	if items == nil {
		items = []attr.Value{}
	}
	return types.ObjectValueMust(svcType.AttrTypes, map[string]attr.Value{
		"description": types.StringValue(row.Description),
		"ports":       types.SetValueMust(svcPortType, items),
	})
}

func svcPortValue(p rulesPort) types.Object {
	v := map[string]attr.Value{
		"protocol":          types.StringValue(p.Protocol),
		"source_ports":      types.StringNull(),
		"destination_ports": types.StringNull(),
		"icmp_type":         types.Int64Null(),
		"icmp_code":         types.Int64Null(),
		"protocol_number":   types.Int64Null(),
	}
	switch p.Protocol {
	case "tcp", "udp", "both":
		v["source_ports"] = rulesNullable(p.Source)
		v["destination_ports"] = rulesNullable(p.Dest)
	case "icmp":
		if p.hasICMP {
			v["icmp_type"] = types.Int64Value(p.ICMPType)
			v["icmp_code"] = types.Int64Value(p.ICMPCode)
		}
	case "other":
		if p.hasNum {
			v["protocol_number"] = types.Int64Value(p.Number)
		}
	}
	return types.ObjectValueMust(svcPortType.AttrTypes, v)
}

// svcPlannedService is a planned service.
type svcPlannedService struct {
	description string
	ports       []rulesPort
}

func svcPlanned(m types.Map) (map[string]svcPlannedService, error) {
	out := map[string]svcPlannedService{}
	if m.IsNull() || m.IsUnknown() {
		return out, nil
	}
	var services map[string]svcModel
	if d := m.ElementsAs(context.Background(), &services, false); d.HasError() {
		return nil, fmt.Errorf("reading the planned services: %v", d)
	}
	for name, s := range services {
		var items []svcPortModel
		if d := s.Ports.ElementsAs(context.Background(), &items, false); d.HasError() {
			return nil, fmt.Errorf("reading service %q's ports: %v", name, d)
		}
		ps := svcPlannedService{description: s.Description.ValueString()}
		for _, it := range items {
			p := rulesPort{Protocol: it.Protocol.ValueString()}
			switch p.Protocol {
			case "tcp", "udp", "both":
				p.Source, p.Dest = it.SourcePorts.ValueString(), it.DestinationPorts.ValueString()
			case "icmp":
				p.ICMPType, p.ICMPCode, p.hasICMP = it.ICMPType.ValueInt64(), it.ICMPCode.ValueInt64(), true
			case "other":
				p.Number, p.hasNum = it.ProtocolNumber.ValueInt64(), true
			}
			ps.ports = append(ps.ports, p)
		}
		sort.Slice(ps.ports, func(i, j int) bool { return svcPortKey(ps.ports[i]) < svcPortKey(ps.ports[j]) })
		out[name] = ps
	}
	return out, nil
}

func svcPortKey(p rulesPort) string {
	return fmt.Sprintf("%d|%s|%s|%d|%d|%d", rulesProtocols[p.Protocol], p.Source, p.Dest, p.ICMPType, p.ICMPCode, p.Number)
}

// svcSame reports whether a router row is the planned service.
func svcSame(row svcRow, s svcPlannedService) bool {
	if row.Description != s.description {
		return false
	}
	have := map[rulesPort]bool{}
	for _, it := range row.Ports {
		have[it.port()] = true
	}
	want := map[rulesPort]bool{}
	for _, p := range s.ports {
		want[p] = true
	}
	if len(have) != len(want) {
		return false
	}
	for p := range want {
		if !have[p] {
			return false
		}
	}
	return true
}

// svcNewItems are a new service's items, as ApplyPort builds new ones.
func svcNewItems(ports []rulesPort) []map[string]any {
	items := make([]map[string]any, 0, len(ports))
	for _, p := range ports {
		items = append(items, svcNewItem(p))
	}
	return items
}

func svcNewItem(p rulesPort) map[string]any {
	it := map[string]any{
		"type": rulesProtocols[p.Protocol], "source_port": "", "dest_port": "", "extype": 0, "exsource_type": 0,
		"exdest_type": 0, "field1": "", "field2": "", "field3": "",
	}
	switch p.Protocol {
	case "tcp", "udp", "both":
		it["source_type"], it["source_port"] = svcSide(p.Source, "")
		it["dest_type"], it["dest_port"] = svcSide(p.Dest, "")
	case "icmp":
		if msg := fmt.Sprintf("%d/%d", p.ICMPType, p.ICMPCode); rulesICMPMessages[msg] {
			it["field1"] = msg
		} else {
			it["field1"], it["field2"], it["field3"] = "-1", p.ICMPType, p.ICMPCode
		}
	case "other":
		it["field1"] = strconv.FormatInt(p.Number, 10)
	}
	return it
}

// svcSide is one side's type and stored port: any is type 0 with none, as
// "" in a new item and "(none)" in an edited one (7054@26107).
func svcSide(text, none string) (int, string) {
	if text == "" {
		return 0, none
	}
	stored, t := rulesStoredPort(text)
	return t, stored
}

// svcEditItems are an update's items: each router item the plan keeps as it
// was, sent back as loaded; each the plan changes, as long as its protocol
// stays, edited in place under its id as ApplyPort edits one; each left
// over, removed as {id}; and the plan's other items, new, at the end.
func svcEditItems(have []svcItem, want []rulesPort) []any {
	pairs, creates, _ := rulesPair(len(want), len(have),
		func(i, j int) bool { return want[i] == have[j].port() },
		func(i, j int) bool { return want[i].Protocol == have[j].port().Protocol },
	)
	edited := map[int]int{} // router item -> planned item
	for _, pr := range pairs {
		edited[pr[1]] = pr[0]
	}
	items := make([]any, 0, len(have)+len(creates))
	for j, it := range have {
		i, ok := edited[j]
		switch {
		case !ok:
			items = append(items, map[string]any{"id": it.ID.num()})
		case want[i] == it.port() && it.raw != nil:
			items = append(items, it.raw)
		default:
			items = append(items, svcEditItem(it, want[i]))
		}
	}
	for _, i := range creates {
		items = append(items, svcNewItem(want[i]))
	}
	return items
}

func svcEditItem(it svcItem, p rulesPort) map[string]any {
	out := map[string]any{}
	for k, v := range it.raw {
		out[k] = v
	}
	out["id"] = it.ID.num()
	out["type"] = rulesProtocols[p.Protocol]
	out["field2"], out["field3"] = 0, 0
	switch p.Protocol {
	case "tcp", "udp", "both":
		out["source_type"], out["source_port"] = svcSide(p.Source, "(none)")
		out["dest_type"], out["dest_port"] = svcSide(p.Dest, "(none)")
		out["field1"] = "(none)"
	case "icmp":
		if msg := fmt.Sprintf("%d/%d", p.ICMPType, p.ICMPCode); rulesICMPMessages[msg] {
			out["field1"] = msg
		} else {
			out["field1"], out["field2"], out["field3"] = "-1", p.ICMPType, p.ICMPCode
		}
	case "other":
		out["field1"] = strconv.FormatInt(p.Number, 10)
	default:
		out["field1"] = "(none)"
	}
	return out
}

// svcRefusal says what uses a service, from the pages that refer to
// services; what it can't tell, it counts.
func svcRefusal(p pages, row svcRow, used int64) string {
	users := svcUsers(p, string(row.ID))
	msg := fmt.Sprintf("- %q (port rule %s) is used %d time(s)", row.Name, row.ID, used)
	if len(users) > 0 {
		msg += ", by " + strings.Join(users, ", ")
	}
	return msg
}

func svcUsers(p pages, id string) []string {
	var users []string
	listed := func(ids string) bool {
		for _, s := range strings.Split(ids, ",") {
			if strings.TrimSpace(s) == id {
				return true
			}
		}
		return false
	}
	var forwards struct {
		Rules []forwardRow `json:"portforwardings"`
	}
	if p.rod(portForwardPage, "portforwardings", &forwards) == nil {
		for _, r := range forwards.Rules {
			if string(r.PortRuleID) == id {
				users = append(users, fmt.Sprintf("port forward %s (%q to %s)", r.ID, r.Name, r.PrivateIP))
			}
		}
	}
	var pinholes struct {
		Rules []pinholeRow `json:"pinholes"`
	}
	if p.rod(pinholesPage, "pinholes", &pinholes) == nil {
		for _, r := range pinholes.Rules {
			if string(r.PortRuleID) == id {
				users = append(users, fmt.Sprintf("IPv6 pinhole %s (to %s)", r.ID, r.PrivateIP))
			}
		}
	}
	var nats struct {
		Rules []staticNATRow `json:"staticNAT"`
	}
	if p.rod(staticNATPage, "staticnats", &nats) == nil {
		for _, r := range nats.Rules {
			if listed(string(r.PortRule)) {
				users = append(users, fmt.Sprintf("static NAT rule %s (%s as %s)", r.ID, r.PrivateIP, r.PublicIP))
			}
		}
	}
	var acl struct {
		Rules []struct {
			ID         rulesScalar `json:"id"`
			PortRuleID rulesScalar `json:"port_rule_id"`
		} `json:"accesscontrols"`
	}
	if p.rod(rulesACLPage, "accesscontrols", &acl) == nil {
		for _, r := range acl.Rules {
			if listed(string(r.PortRuleID)) {
				users = append(users, fmt.Sprintf("access control rule %s", r.ID))
			}
		}
	}
	return users
}
