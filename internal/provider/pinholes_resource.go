// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// IPv6 Pinholes (Security & Firewall > IPv6 Pinholes, chunks 4683 and 4215)
// lists cgi_firewall_pinholes.js's ROD pinholes.pinholes, each {id, enable,
// publicIP, publicDomain, privateIP, port_rule_id, schedule_rule_id}, with
// the port rules and schedule rules they refer to (firewall spec 2.6).
// publicIP is "-1" for any external host, an IPv6 address, or "" when
// publicDomain holds a domain name.
//
// Its Apply sends one db.cgi request, {"type":"edit","to":"pinholerule",
// "body":[...]}, with no wait: creates, then updates, then deletes
// (saveButton, 4215@38339). A pinhole on a named service sends its
// port_rule_id; one on typed ports (Custom) sends ports, from which the
// router makes an unnamed port rule, and on update the rule's existing
// port_rule_id too. schedule_rule_id is a number, 0 for Always. A delete is
// {id, port_rule_id} with port_rule_id the row's displayed port text or
// service label, as the page sends it (deleteRule, 4215@43004): whether the
// router reads it is unknown, so this resource sends what the router has
// always been sent.
//
// Where this resource differs from the page: a new pinhole's typed ports are
// sent one item per port, with "a:b" and dest_type 2 for a range, as the
// page's update path builds them; its create path copies the whole Port text
// into every item, which works only for the single port its input allows. A
// pinhole moving between a service and typed ports is deleted and created,
// so that no update sends a service's id with typed ports (the page's update
// for Custom sends the row's existing port_rule_id, which may be a
// service's).
//
// The router stores a pinhole's internal address as text and never rewrites
// it when the prefix Verizon delegates changes, so a pinhole may name its host
// relative to that prefix instead (relative_ipv6.go): a subnet ID and an
// interface ID, composed with the router's current delegated prefix at each
// apply, and read back as such while the stored address lies in it.
//
// Pinholes have no key. A planned pinhole updates a router one in place,
// keeping its ids, when both are on a service or both on typed ports and
// they share the internal address and what they open, or else what they
// open, or else the internal address.

// pinholeRow is a pinhole as the router stores it.
type pinholeRow struct {
	ID             rulesScalar `json:"id"`
	Enable         rulesScalar `json:"enable"`
	PublicIP       string      `json:"publicIP"`
	PublicDomain   string      `json:"publicDomain"`
	PrivateIP      string      `json:"privateIP"`
	PortRuleID     rulesScalar `json:"port_rule_id"`
	ScheduleRuleID rulesScalar `json:"schedule_rule_id"`
}

// pinholeProtocols are the page's protocol select for Custom.
var pinholeProtocols = []string{"tcp", "udp", "both"}

// pinholeHostname is validHostname's shape (app.js@45283), loosely: labels
// of letters, digits and hyphens joined by dots.
var pinholeHostname = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

var pinholeType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"enabled":               types.BoolType,
	"external_host":         types.StringType,
	"internal_address":      types.StringType,
	"internal_subnet_id":    types.StringType,
	"internal_interface_id": types.StringType,
	"protocol":              types.StringType,
	"ports":                 types.SetType{ElemType: types.StringType},
	"service":               types.StringType,
	"schedule":              types.StringType,
}}

type pinholesModel struct {
	ID    types.String `tfsdk:"id"`
	Rules types.Set    `tfsdk:"rules"`
}

type pinholeModel struct {
	Enabled             types.Bool   `tfsdk:"enabled"`
	ExternalHost        types.String `tfsdk:"external_host"`
	InternalAddress     types.String `tfsdk:"internal_address"`
	InternalSubnet      types.String `tfsdk:"internal_subnet_id"`
	InternalInterfaceID types.String `tfsdk:"internal_interface_id"`
	Protocol            types.String `tfsdk:"protocol"`
	Ports               types.Set    `tfsdk:"ports"`
	Service             types.String `tfsdk:"service"`
	Schedule            types.String `tfsdk:"schedule"`
}

// pinholeView is a pinhole's meaning.
type pinholeView struct {
	enabled  bool
	external string // "" for any
	addr     string
	spec     rulesSpec
	schedule string
}

func (v pinholeView) same(o pinholeView) bool {
	return v.enabled == o.enabled && rulesSameAddr(v.external, o.external) && rulesSameAddr(v.addr, o.addr) &&
		v.spec.key() == o.spec.key() && v.schedule == o.schedule
}

func pinholeRows(p pages) ([]pinholeRow, error) {
	var table struct {
		Rules []pinholeRow `json:"pinholes"`
	}
	if err := p.rod(pinholesPage, "pinholes", &table); err != nil {
		return nil, err
	}
	return table.Rules, nil
}

func pinholeViewOf(r pinholeRow, t *svcTable, s rulesSchedules) pinholeView {
	v := pinholeView{enabled: r.Enable.on(), addr: r.PrivateIP, spec: t.spec(r.PortRuleID)}
	switch r.PublicIP {
	case "-1":
	case "":
		v.external = r.PublicDomain
	default:
		v.external = r.PublicIP
	}
	v.schedule = rulesScheduleText(s.name(r.ScheduleRuleID))
	return v
}

// NewPinholesResource returns `cr1000_pinholes`.
func NewPinholesResource() resource.Resource {
	return &singleton[pinholesModel]{
		name:  "pinholes",
		what:  "the IPv6 pinholes",
		pages: []string{pinholesPage, connIPv6Page},
		schema: schema.Schema{
			MarkdownDescription: "The router's IPv6 pinholes, as Security & Firewall > IPv6 Pinholes lists them: every " +
				"one, so that a pinhole the configuration doesn't hold is deleted, and `rules = []` keeps the router " +
				"without any. The router has one table: creating this resource adopts it, and destroying it changes nothing.\n\n" +
				"The router keeps each pinhole's address as stored, and never moves it when the prefix Verizon delegates " +
				"changes: once the host's old address is gone, the pinhole opens only that stale one. A pinhole that names " +
				"its host by `internal_subnet_id` and `internal_interface_id` is composed with the prefix the router holds " +
				"at each apply, so that the plan after a change moves it, and neither the configuration nor the state holds " +
				"the address.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"rules": schema.SetNestedAttribute{
					MarkdownDescription: "The pinholes (`pinholes`).",
					Required:            true,
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"enabled": schema.BoolAttribute{
							MarkdownDescription: "Whether the pinhole is open (`enable`); `true` by default.",
							Optional:            true,
							Computed:            true,
							Default:             booldefault.StaticBool(true),
						},
						"external_host": schema.StringAttribute{
							MarkdownDescription: "The external host let in: an IPv6 address (`publicIP`) or a domain name " +
								"(`publicDomain`); unset for any (`publicIP` `-1`).",
							Optional:   true,
							Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"internal_address": schema.StringAttribute{
							MarkdownDescription: "The internal host's IPv6 address (`privateIP`), for an address outside the " +
								"delegated prefix; one inside it is written as `internal_subnet_id` and `internal_interface_id`. " +
								"An address written in another form than the router's, such as compressed, reads as written.",
							Optional:   true,
							Validators: []validator.String{rulesAddrValidator{v6: true}},
						},
						"internal_subnet_id": schema.StringAttribute{
							MarkdownDescription: "With `internal_interface_id`, in place of `internal_address`: the subnet " +
								"between the router's delegated prefix and the interface ID, in lower-case hexadecimal, zero-padded " +
								"to the subnet's width (two digits under a /56). The LAN's is `cr1000_ipv6`'s `subnet_id`.",
							Optional:   true,
							Validators: []validator.String{stringvalidator.RegexMatches(subnetIDPattern, "must be lower-case hexadecimal")},
						},
						"internal_interface_id": schema.StringAttribute{
							MarkdownDescription: "With `internal_subnet_id`, in place of `internal_address`: the host's " +
								"interface ID, its address's low 64 bits as four groups of lower-case hexadecimal without leading " +
								"zeros, such as an EUI-64's `be24:11ff:fe0b:769e`.",
							Optional: true,
							Validators: []validator.String{stringvalidator.RegexMatches(interfaceIDPattern,
								"must be four groups of lower-case hexadecimal without leading zeros, as in be24:11ff:fe0b:769e")},
						},
						"protocol": schema.StringAttribute{
							MarkdownDescription: "The protocol of typed ports, the page's Custom: " + quoted(pinholeProtocols) +
								" (the items' `type`). Set this and `ports`, or `service`.",
							Optional:   true,
							Validators: []validator.String{stringvalidator.OneOf(pinholeProtocols...)},
						},
						"ports": schema.SetAttribute{
							MarkdownDescription: "The ports opened, each `\"p\"` or a range `\"a-b\"` (the items' `dest_port`).",
							ElementType:         types.StringType,
							Optional:            true,
							Validators: []validator.Set{
								setvalidator.SizeAtLeast(1),
								setvalidator.ValueStringsAre(rulesPortValidator{}),
							},
						},
						"service": schema.StringAttribute{
							MarkdownDescription: "A named service (`port_rule_id`) with a TCP or UDP port, in place of " +
								"`protocol` and `ports`: a key of `services` or `factory_services` in `cr1000_services`.",
							Optional:   true,
							Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
						},
						"schedule": schema.StringAttribute{
							MarkdownDescription: "The schedule rule the pinhole follows, by name (`schedule_rule_id`): a key " +
								"of `cr1000_schedules`' `rules`; unset for Always.",
							Optional: true,
						},
					}},
				},
			},
		},
		validate: func(config *pinholesModel, diags *diag.Diagnostics) {
			rules, ok := pinholeConfigRules(config.Rules)
			if !ok {
				return
			}
			for _, r := range rules {
				if msg := pinholeCheck(r); msg != "" {
					diags.AddAttributeError(path.Root("rules"), "Invalid IPv6 pinhole", msg)
				}
			}
		},
		read: func(p pages, prior *pinholesModel) (*pinholesModel, error) {
			rows, err := pinholeRows(p)
			if err != nil {
				return nil, err
			}
			t, err := rulesReadPortRules(p, pinholesPage)
			if err != nil {
				return nil, err
			}
			s, err := rulesReadSchedules(p, pinholesPage)
			if err != nil {
				return nil, err
			}
			prefix, havePrefix := delegatedPrefix(p)
			var priorAddrs []string
			if prev, ok := pinholeConfigRules(prior.Rules); ok {
				for _, r := range prev {
					priorAddrs = append(priorAddrs, r.InternalAddress.ValueString(), r.ExternalHost.ValueString())
				}
			}
			elems := []attr.Value{}
			seen := map[string]bool{}
			for _, r := range rows {
				v := pinholeViewOf(r, t, s)
				// An address in the delegated prefix reads relative to it; any
				// other, such as one a rotation left behind, as stored.
				addr := types.StringValue(rulesKeepText(v.addr, priorAddrs))
				subnet, interfaceID := types.StringNull(), types.StringNull()
				if havePrefix {
					if sid, i, ok := splitAddress(prefix, v.addr); ok {
						addr, subnet, interfaceID = types.StringNull(), types.StringValue(sid), types.StringValue(i)
					}
				}
				obj := types.ObjectValueMust(pinholeType.AttrTypes, map[string]attr.Value{
					"enabled":               types.BoolValue(v.enabled),
					"external_host":         rulesNullable(rulesKeepText(v.external, priorAddrs)),
					"internal_address":      addr,
					"internal_subnet_id":    subnet,
					"internal_interface_id": interfaceID,
					"protocol":              rulesNullable(v.spec.Protocol),
					"ports":                 rulesStringSet(v.spec.Ports),
					"service":               rulesNullable(v.spec.Service),
					"schedule":              s.name(r.ScheduleRuleID),
				})
				if k := obj.String(); !seen[k] {
					seen[k] = true
					elems = append(elems, obj)
				}
			}
			return &pinholesModel{ID: keepID(prior.ID), Rules: types.SetValueMust(pinholeType, elems)}, nil
		},
		writes: func(p pages, plan, _, _ *pinholesModel) ([]client.Write, error) {
			rows, err := pinholeRows(p)
			if err != nil {
				return nil, err
			}
			t, err := rulesReadPortRules(p, pinholesPage)
			if err != nil {
				return nil, err
			}
			s, err := rulesReadSchedules(p, pinholesPage)
			if err != nil {
				return nil, err
			}
			planned, err := pinholePlanned(plan.Rules, p)
			if err != nil {
				return nil, err
			}
			have := make([]pinholeView, len(rows))
			for j, r := range rows {
				have[j] = pinholeViewOf(r, t, s)
			}
			kind := func(i, j int) bool { return (planned[i].spec.Service == "") == (have[j].spec.Service == "") }
			pairs, creates, deletes := rulesPair(len(planned), len(rows),
				func(i, j int) bool { return planned[i].same(have[j]) },
				func(i, j int) bool {
					return kind(i, j) && rulesSameAddr(planned[i].addr, have[j].addr) && planned[i].spec.key() == have[j].spec.key()
				},
				func(i, j int) bool { return kind(i, j) && planned[i].spec.key() == have[j].spec.key() },
				func(i, j int) bool { return kind(i, j) && rulesSameAddr(planned[i].addr, have[j].addr) },
			)
			var body []map[string]any
			for _, i := range creates {
				e, err := pinholeElement("create", planned[i], t, s)
				if err != nil {
					return nil, err
				}
				body = append(body, e)
			}
			sort.Slice(pairs, func(a, b int) bool { return pairs[a][1] < pairs[b][1] })
			for _, pr := range pairs {
				v, row := planned[pr[0]], rows[pr[1]]
				if v.same(have[pr[1]]) {
					continue
				}
				e, err := pinholeElement("update", v, t, s)
				if err != nil {
					return nil, err
				}
				e["id"] = row.ID.num()
				if v.spec.Service == "" {
					e["port_rule_id"] = row.PortRuleID.num()
				}
				body = append(body, e)
			}
			for _, j := range deletes {
				body = append(body, map[string]any{"id": rows[j].ID.num(), "port_rule_id": pinholeLabel(t, rows[j].PortRuleID), "type": "delete"})
			}
			if len(body) == 0 {
				return nil, nil
			}
			return []client.Write{{DB: rulesEdit("pinholerule", body)}}, nil
		},
	}
}

// pinholeElement is a create or update element, as saveButton builds them,
// without an update's ids.
func pinholeElement(op string, v pinholeView, t *svcTable, s rulesSchedules) (map[string]any, error) {
	sched, err := s.id(rulesNullable(v.schedule))
	if err != nil {
		return nil, err
	}
	e := map[string]any{
		"type": op, "enable": rulesFlag(v.enabled), "publicIP": "-1", "publicDomain": "", "privateIP": v.addr,
		"schedule_rule_id": rulesScalar(sched).num(),
	}
	switch {
	case v.external == "":
	case pinholeIsAddr(v.external):
		e["publicIP"] = v.external
	default:
		e["publicIP"], e["publicDomain"] = "", v.external
	}
	if v.spec.Service != "" {
		id, err := t.serviceID(v.spec.Service)
		if err != nil {
			return nil, err
		}
		if !pinholeServiceOK(t, id) {
			return nil, fmt.Errorf("service %q has no TCP or UDP port, which the pinholes page requires of a service", v.spec.Service)
		}
		e["port_rule_id"] = id.num()
		return e, nil
	}
	e["ports"] = rulesCustomItems(v.spec.Protocol, v.spec.Ports)
	return e, nil
}

func pinholeIsAddr(text string) bool { return rulesIPv6(text) }

// pinholeServiceOK reports whether a service has a TCP or UDP item, as the
// page's service list requires (IK(true), 6563@11279).
func pinholeServiceOK(t *svcTable, id rulesScalar) bool {
	for _, it := range t.byID[string(id)].Ports {
		switch rulesProtocolName(it.Type) {
		case "tcp", "udp":
			return true
		}
	}
	return false
}

// pinholeLabel is what the page shows for a row's port rule, which its
// delete sends as port_rule_id: a service's name and description, or the
// typed ports.
func pinholeLabel(t *svcTable, id rulesScalar) string {
	r, ok := t.byID[string(id)]
	if !ok {
		return ""
	}
	if r.Name != "" && pinholeServiceOK(t, id) {
		if r.Description != "" {
			return r.Name + " (" + r.Description + ")"
		}
		return r.Name
	}
	var ports []string
	for _, it := range r.Ports {
		ports = append(ports, rulesPortText(it.DestPort))
	}
	return strings.Join(ports, ",")
}

func pinholeConfigRules(set types.Set) ([]pinholeModel, bool) {
	if set.IsNull() || set.IsUnknown() {
		return nil, false
	}
	var rules []pinholeModel
	if d := set.ElementsAs(context.Background(), &rules, false); d.HasError() {
		return nil, false
	}
	return rules, true
}

// pinholeCheck returns why the page would refuse a pinhole, or "".
func pinholeCheck(r pinholeModel) string {
	if r.Protocol.IsUnknown() || r.Service.IsUnknown() || r.Ports.IsUnknown() || r.ExternalHost.IsUnknown() {
		return ""
	}
	switch {
	case r.Protocol.IsNull() == r.Service.IsNull():
		return "Each pinhole sets either protocol and ports, or service."
	case !r.Service.IsNull() && !r.Ports.IsNull():
		return fmt.Sprintf("The pinhole on service %q takes no ports: the service has them.", r.Service.ValueString())
	case !r.Protocol.IsNull() && r.Ports.IsNull():
		return "A pinhole on typed ports needs ports."
	}
	if !r.InternalAddress.IsUnknown() && !r.InternalSubnet.IsUnknown() && !r.InternalInterfaceID.IsUnknown() {
		relative := !r.InternalSubnet.IsNull() || !r.InternalInterfaceID.IsNull()
		switch {
		case r.InternalAddress.IsNull() == !relative:
			return "Each pinhole names its host either by internal_address, or by internal_subnet_id and internal_interface_id."
		case relative && (r.InternalSubnet.IsNull() || r.InternalInterfaceID.IsNull()):
			return "internal_subnet_id and internal_interface_id go together."
		}
	}
	if h := r.ExternalHost.ValueString(); !r.ExternalHost.IsNull() && !pinholeIsAddr(h) && !pinholeHostname.MatchString(h) {
		return fmt.Sprintf("external_host %q is neither an IPv6 address nor a domain name.", h)
	}
	return ""
}

// pinholePlanned is the planned pinholes, each host's address composed with
// the router's delegated prefix where the configuration names it relative to
// the prefix.
func pinholePlanned(set types.Set, p pages) ([]pinholeView, error) {
	rules, ok := pinholeConfigRules(set)
	if !ok {
		return nil, fmt.Errorf("the planned pinholes aren't known")
	}
	prefix, havePrefix := delegatedPrefix(p)
	out := make([]pinholeView, 0, len(rules))
	for _, r := range rules {
		addr := r.InternalAddress.ValueString()
		switch {
		case !r.InternalInterfaceID.IsNull():
			if !havePrefix {
				return nil, fmt.Errorf("the router holds no delegated prefix (cgi_ipv6.js's ipv6_wan_prefix) to compose "+
					"the pinhole to %s with", r.InternalInterfaceID.ValueString())
			}
			a, err := composeAddress(prefix, r.InternalSubnet.ValueString(), r.InternalInterfaceID.ValueString())
			if err != nil {
				return nil, err
			}
			addr = a.String()
		case havePrefix:
			if _, _, in := splitAddress(prefix, addr); in {
				return nil, fmt.Errorf("internal_address %s lies in the router's delegated prefix, which rotates: write it "+
					"as internal_subnet_id and internal_interface_id, so that it follows the prefix", addr)
			}
		}
		out = append(out, pinholeView{
			enabled:  r.Enabled.ValueBool(),
			external: r.ExternalHost.ValueString(),
			addr:     addr,
			spec: rulesSpec{
				Service: r.Service.ValueString(), Protocol: r.Protocol.ValueString(),
				Ports: rulesSortPorts(rulesSetStrings(r.Ports)),
			},
			schedule: rulesScheduleText(r.Schedule),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if a, b := out[i].addr, out[j].addr; a != b {
			return a < b
		}
		return out[i].spec.key() < out[j].spec.key()
	})
	return out, nil
}
