// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The DNS Server page (Network Settings > DNS Server, chunk 8021), with DNS
// Server Create and DNS Server Setting (chunk 8034) and Add Custom Exception
// (chunks 4683 and 4268), edits cgi_dns_server.js:
//
//   - The local host records, in slots: dns_ip<n> and dns_name<n> for IPv4,
//     dns_ipv6_ip<n> and dns_ipv6_name<n> for IPv6, n 0 to 63
//     (gnMaxNumDnsIP). The pages add a record to a free slot and remove one
//     by blanking its slot, without renumbering, each saved with action
//     dnsmasq_reload and a wait of 4 s (spec 2.3, 3.3). The list also shows
//     the DHCP and NDP hosts the router resolves (get_dhcp_hosts,
//     get_ipv6_ndp_hosts), which are not records and are left out.
//   - DNS rebind protection, stop_rebind_enable, and its exceptions,
//     pass_ip<n> and pass_sub<n> (a network and its prefix length): the four
//     presets in slots 0 to 3, custom ranges in 4 to 9. The page's Apply
//     Changes saves both with action dnsmasq_restart and a wait of 2 s
//     (dns_rebind_apply, spec 2.4).
//
// This resource writes every record change in one dnsmasq_reload save, and
// every rebind change in one dnsmasq_restart save, as the page does when
// several edits are pending in its store.
const dnsServerPage = "dns_server"

const (
	dnsSlots          = 64 // gnMaxNumDnsIP, per address family
	rebindSlots       = 10 // pass_ip0 to pass_ip9; the page never reads slot 10
	rebindPresetSlots = 4  // slots 0 to 3 hold the presets
	rebindCustomMax   = rebindSlots - rebindPresetSlots
)

// dnsFamilies are the record slots' keys, by address family.
var dnsFamilies = [2]struct{ ip, name string }{
	{"dns_ip", "dns_name"},
	{"dns_ipv6_ip", "dns_ipv6_name"},
}

func dnsFamily(v6 bool) struct{ ip, name string } {
	if v6 {
		return dnsFamilies[1]
	}
	return dnsFamilies[0]
}

// rebindPresets are the four exceptions the page offers as presets
// (select_entries, spec 2.4), which it keeps in slots 0 to 3.
var rebindPresets = []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"}

func isRebindPreset(cidr string) bool {
	for _, p := range rebindPresets {
		if p == cidr {
			return true
		}
	}
	return false
}

// The host name checks of DNS Server Setting: what its input lets through
// (check_input), and for IPv4 records the pattern examing_dns_mapping_input
// requires (8034.b5ad233f.js@7414), less the backslash its class names, which
// the input can't take.
var (
	dnsNameChars = regexp.MustCompile(`^[A-Za-z0-9_+,.-]+$`)
	dnsIPv4Name  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*[a-zA-Z0-9]$`)
)

var dnsRecordType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"host_name": types.StringType,
	"address":   types.StringType,
}}

type dnsModel struct {
	ID               types.String `tfsdk:"id"`
	Records          types.Set    `tfsdk:"records"`
	RebindProtection types.Bool   `tfsdk:"rebind_protection"`
	RebindExceptions types.Set    `tfsdk:"rebind_exceptions"`
}

type dnsRecordModel struct {
	HostName types.String `tfsdk:"host_name"`
	Address  types.String `tfsdk:"address"`
}

// dnsRecord is a record as a slot holds it.
type dnsRecord struct {
	v6            bool
	name, address string
}

// readDNSRecords reads the record slots. A slot holds a record when its
// address or its name is set: the list goes by the address and the add page
// by the name (spec 3.3), and this resource takes either, so that a slot one
// of them takes as used is never written over, and a half-blank one is
// removed.
func readDNSRecords(p pages) []slotRow[dnsRecord] {
	var rows []slotRow[dnsRecord]
	for f, fam := range dnsFamilies {
		for n := range dnsSlots {
			ip, name := p.value(dnsServerPage, slotKey(fam.ip, n)), p.value(dnsServerPage, slotKey(fam.name, n))
			if ip == "" && name == "" {
				continue
			}
			rows = append(rows, slotRow[dnsRecord]{n, dnsRecord{v6: f == 1, name: name, address: ip}})
		}
	}
	return rows
}

// readRebindExceptions reads the exception slots 0 to 9; a slot holds one
// when both its keys are set, as the page lists them.
func readRebindExceptions(p pages) []slotRow[string] {
	var rows []slotRow[string]
	for n := range rebindSlots {
		ip, sub := p.value(dnsServerPage, slotKey("pass_ip", n)), p.value(dnsServerPage, slotKey("pass_sub", n))
		if ip != "" && sub != "" {
			rows = append(rows, slotRow[string]{n, ip + "/" + sub})
		}
	}
	return rows
}

// plannedDNSRecords are a set's records, sorted, each in the family of its
// address.
func plannedDNSRecords(s types.Set) ([]dnsRecord, error) {
	var models []dnsRecordModel
	if diags := s.ElementsAs(context.Background(), &models, false); diags.HasError() {
		return nil, fmt.Errorf("reading the planned records: %v", diags)
	}
	out := make([]dnsRecord, 0, len(models))
	for _, m := range models {
		a := m.Address.ValueString()
		out = append(out, dnsRecord{v6: strings.Contains(a, ":"), name: m.HostName.ValueString(), address: a})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.v6 != b.v6 {
			return !a.v6
		}
		if a.name != b.name {
			return a.name < b.name
		}
		return a.address < b.address
	})
	return out, nil
}

// dhcpHostNames are the names get_dhcp_hosts lists, [name, address] pairs;
// none when the page's value doesn't read as such.
func dhcpHostNames(p pages) map[string]bool {
	var hosts [][]any
	names := map[string]bool{}
	if p.rod(dnsServerPage, "get_dhcp_hosts", &hosts) != nil {
		return names
	}
	for _, h := range hosts {
		if len(h) > 0 {
			if s, ok := h[0].(string); ok {
				names[s] = true
			}
		}
	}
	return names
}

// checkDNSAddress is the add page's address check: an IPv4 address other
// than 0.0.0.0, or an IPv6 address.
func checkDNSAddress(s string) error {
	if strings.Contains(s, ":") {
		return checkIPv6(s)
	}
	a, err := parseIPv4(s)
	if err == nil && a.IsUnspecified() {
		return fmt.Errorf("%q: the page refuses 0.0.0.0", s)
	}
	return err
}

// checkRebindException is Add Custom Exception's range check: an IPv4
// network that lies inside 127.0.0.0/8, 10.0.0.0/8, 172.16.0.0/12 or
// 192.168.0.0/16 (I2, 4268.76864205.js@4071). The page asks a range under
// 10.0.0.0/8 for a prefix of at least 12 (4268.76864205.js@5140), which spec
// 16 lists as an interface bug, since the preset 10.0.0.0/8 itself is
// shorter; this resource takes any range inside the four.
func checkRebindException(s string) error {
	p, err := parsePrefix(s, false, 0, 32)
	if err != nil {
		return err
	}
	for _, r := range rebindPresets {
		rp := netip.MustParsePrefix(r)
		if rp.Bits() <= p.Bits() && rp.Contains(p.Addr()) {
			return nil
		}
	}
	return fmt.Errorf("%q is outside 127.0.0.0/8, 10.0.0.0/8, 172.16.0.0/12 and 192.168.0.0/16", s)
}

// NewDNSResource returns `cr1000_dns`.
func NewDNSResource() resource.Resource {
	return &singleton[dnsModel]{
		name:  "dns",
		what:  "the DNS server settings",
		pages: []string{dnsServerPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's DNS server, as Network Settings > DNS Server sets it: its local host " +
				"records and DNS rebind protection. The router has one: creating this resource adopts its settings, " +
				"and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"records": schema.SetNestedAttribute{
					MarkdownDescription: "The local host records: every one, so that a record the configuration doesn't " +
						"name is removed, and `records = []` keeps the router without any. IPv4 records are " +
						"`dns_ip<n>` and `dns_name<n>`, IPv6 records `dns_ipv6_ip<n>` and `dns_ipv6_name<n>`, at most " +
						"64 of each. The page's DHCP and NDP rows, the router's own clients, are not records.",
					Required: true,
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"host_name": schema.StringAttribute{
							MarkdownDescription: "The host name (`dns_name<n>` or `dns_ipv6_name<n>`): 1 to 63 letters, " +
								"digits and `_ + , . -`. For an IPv4 " +
								"record, as the page requires: unique among the IPv4 records, at least 2 characters " +
								"starting and ending with a letter or digit, of letters, digits and `. _ -`, labels of " +
								"at most 63, and not the name of a DHCP client.",
							Required: true,
							Validators: []validator.String{
								stringvalidator.LengthBetween(1, 63),
								stringvalidator.RegexMatches(dnsNameChars, "may hold only letters, digits and _ + , . -"),
							},
						},
						"address": schema.StringAttribute{
							MarkdownDescription: "The address (`dns_ip<n>` or `dns_ipv6_ip<n>`): IPv4, other than " +
								"`0.0.0.0`, or IPv6 in canonical form (RFC 5952). Its family decides which slots hold the record.",
							Required: true,
							Validators: []validator.String{stringCheck{
								description: "an IPv4 address other than 0.0.0.0, or a canonical IPv6 address",
								check:       checkDNSAddress,
							}},
						},
					}},
				},
				"rebind_protection": storedBool("Whether DNS rebind protection is on (`stop_rebind_enable`)."),
				"rebind_exceptions": schema.SetAttribute{
					MarkdownDescription: "The ranges DNS rebind protection lets through (`pass_ip<n>` and `pass_sub<n>`): " +
						"every one, so that `rebind_exceptions = []` keeps none. Each is an IPv4 network as " +
						"`address/length` inside 127.0.0.0/8, 10.0.0.0/8, 172.16.0.0/12 or 192.168.0.0/16. The presets " +
						"`" + strings.Join(rebindPresets, "`, `") + "` take slots 0 to 3, and at most six other ranges " +
						"slots 4 to 9.",
					ElementType: types.StringType,
					Required:    true,
					Validators: []validator.Set{setvalidator.ValueStringsAre(stringCheck{
						description: "an IPv4 range inside the private and loopback ranges",
						check:       checkRebindException,
					})},
				},
			},
		},
		validate: validateDNS,
		read: func(p pages, prior *dnsModel) (*dnsModel, error) {
			type pair struct{ name, address string }
			var recs []pair
			for _, r := range readDNSRecords(p) {
				recs = append(recs, pair{r.value.name, r.value.address})
			}
			records := []attr.Value{}
			for _, r := range uniqueValues(recs) {
				records = append(records, types.ObjectValueMust(dnsRecordType.AttrTypes, map[string]attr.Value{
					"host_name": types.StringValue(r.name),
					"address":   types.StringValue(r.address),
				}))
			}
			var exceptions []string
			for _, r := range readRebindExceptions(p) {
				exceptions = append(exceptions, r.value)
			}
			return &dnsModel{
				ID:               keepID(prior.ID),
				Records:          types.SetValueMust(dnsRecordType, records),
				RebindProtection: p.flagValue(dnsServerPage, "stop_rebind_enable"),
				RebindExceptions: stringSet(uniqueValues(exceptions)),
			}, nil
		},
		writes: func(p pages, plan, _, _ *dnsModel) ([]client.Write, error) {
			var out []client.Write
			if !plan.Records.IsUnknown() && !plan.Records.IsNull() {
				changes, err := dnsRecordChanges(p, plan.Records)
				if err != nil {
					return nil, err
				}
				if len(changes) > 0 {
					out = append(out, client.Write{Action: "dnsmasq_reload", Changes: changes, Wait: 4 * time.Second})
				}
			}
			changes, err := dnsRebindChanges(p, plan)
			if err != nil {
				return nil, err
			}
			if len(changes) > 0 {
				out = append(out, client.Write{Action: "dnsmasq_restart", Changes: changes, Wait: 2 * time.Second})
			}
			return out, nil
		},
	}
}

func validateDNS(config *dnsModel, diags *diag.Diagnostics) {
	if !config.Records.IsUnknown() && !config.Records.IsNull() && fullyKnown(config.Records) {
		recs, err := plannedDNSRecords(config.Records)
		if err != nil {
			diags.AddAttributeError(path.Root("records"), "Invalid records", err.Error())
			return
		}
		count := map[bool]int{}
		names := map[string]bool{}
		for _, r := range recs {
			count[r.v6]++
			if r.v6 {
				continue
			}
			if !dnsIPv4Name.MatchString(r.name) {
				diags.AddAttributeError(path.Root("records"), "Invalid host name",
					fmt.Sprintf("%q: an IPv4 record's name must be at least 2 characters, start and end with a letter "+
						"or digit, and hold only letters, digits and . _ -, as the page requires.", r.name))
			}
			for _, label := range strings.Split(r.name, ".") {
				if len(label) > 63 {
					diags.AddAttributeError(path.Root("records"), "Invalid host name",
						fmt.Sprintf("%q: a label is longer than 63 characters.", r.name))
					break
				}
			}
			if names[r.name] {
				diags.AddAttributeError(path.Root("records"), "Duplicate host name",
					fmt.Sprintf("%q names two IPv4 records; the page requires IPv4 names to be unique.", r.name))
			}
			names[r.name] = true
		}
		for v6, n := range count {
			if n > dnsSlots {
				diags.AddAttributeError(path.Root("records"), "Too many records",
					fmt.Sprintf("The router holds at most %d %s records; the configuration has %d.", dnsSlots, family(v6), n))
			}
		}
	}
	if fullyKnown(config.RebindExceptions) {
		custom := 0
		for _, e := range setStrings(config.RebindExceptions) {
			if !isRebindPreset(e) {
				custom++
			}
		}
		if custom > rebindCustomMax {
			diags.AddAttributeError(path.Root("rebind_exceptions"), "Too many exceptions",
				fmt.Sprintf("Custom exceptions can't exceed %d, as the page says; the configuration has %d besides the presets.",
					rebindCustomMax, custom))
		}
	}
}

func family(v6 bool) string {
	if v6 {
		return "IPv6"
	}
	return "IPv4"
}

// dnsRecordChanges blanks the slot of each record the plan drops, and puts
// each record it adds in a free slot of its family: the slot a record of the
// same family and name was just removed from, as the page's edit rewrites a
// record in place, or else the first slot whose address and name are both
// empty.
func dnsRecordChanges(p pages, records types.Set) ([]client.Change, error) {
	want, err := plannedDNSRecords(records)
	if err != nil {
		return nil, err
	}
	removed, added := diffSlots(readDNSRecords(p), want)
	st := newSlotStore(p, dnsServerPage)
	type famName struct {
		v6   bool
		name string
	}
	freed := map[famName][]int{}
	for _, r := range removed {
		fam := dnsFamily(r.value.v6)
		st.set(slotKey(fam.ip, r.slot), "")
		st.set(slotKey(fam.name, r.slot), "")
		k := famName{r.value.v6, r.value.name}
		freed[k] = append(freed[k], r.slot)
	}
	dhcpHosts := dhcpHostNames(p)
	var rest []dnsRecord
	for _, rec := range added {
		if !rec.v6 && dhcpHosts[rec.name] {
			return nil, fmt.Errorf("%q is the name of a DHCP client of the router, which the page refuses for a record", rec.name)
		}
		k := famName{rec.v6, rec.name}
		if s := freed[k]; len(s) > 0 {
			fam := dnsFamily(rec.v6)
			st.set(slotKey(fam.ip, s[0]), rec.address)
			st.set(slotKey(fam.name, s[0]), rec.name)
			freed[k] = s[1:]
			continue
		}
		rest = append(rest, rec)
	}
	for _, rec := range rest {
		fam := dnsFamily(rec.v6)
		slot := -1
		for n := range dnsSlots {
			ip, name := slotKey(fam.ip, n), slotKey(fam.name, n)
			if st.has(ip) && st.has(name) && st.get(ip) == "" && st.get(name) == "" {
				slot = n
				break
			}
		}
		if slot < 0 {
			return nil, fmt.Errorf("the router has no free %s record slot for %s", family(rec.v6), rec.name)
		}
		st.set(slotKey(fam.ip, slot), rec.address)
		st.set(slotKey(fam.name, slot), rec.name)
	}
	return st.changes(), nil
}

// dnsRebindChanges sets rebind protection, blanks the slots of the
// exceptions the plan drops, and puts each exception it adds where the pages
// do: a preset in the first of slots 0 to 3 whose network is empty, a custom
// range in the first such of slots 4 to 9 (spec 2.4, 4.3). With slots 0 to 3
// taken, the page's preset selector would write over slot 4; this resource
// takes the first empty one of 4 to 9 instead.
func dnsRebindChanges(p pages, plan *dnsModel) ([]client.Change, error) {
	st := newSlotStore(p, dnsServerPage)
	if v := plan.RebindProtection; !v.IsNull() && !v.IsUnknown() {
		st.set("stop_rebind_enable", map[bool]string{true: "1", false: "0"}[v.ValueBool()])
	}
	if fullyKnown(plan.RebindExceptions) && !plan.RebindExceptions.IsNull() {
		removed, added := diffSlots(readRebindExceptions(p), setStrings(plan.RebindExceptions))
		for _, r := range removed {
			st.set(slotKey("pass_ip", r.slot), "")
			st.set(slotKey("pass_sub", r.slot), "")
		}
		free := func(lo, hi int) int {
			for n := lo; n < hi; n++ {
				ip := slotKey("pass_ip", n)
				if st.has(ip) && st.has(slotKey("pass_sub", n)) && st.get(ip) == "" {
					return n
				}
			}
			return -1
		}
		for _, e := range added {
			slot := -1
			if isRebindPreset(e) {
				slot = free(0, rebindPresetSlots)
			}
			if slot < 0 {
				slot = free(rebindPresetSlots, rebindSlots)
			}
			if slot < 0 {
				return nil, fmt.Errorf("the router has no free exception slot for %s: custom exceptions can't exceed %d", e, rebindCustomMax)
			}
			i := strings.LastIndexByte(e, '/')
			st.set(slotKey("pass_ip", slot), e[:i])
			st.set(slotKey("pass_sub", slot), e[i+1:])
		}
	}
	return st.changes(), nil
}
