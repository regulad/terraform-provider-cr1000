// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"math/bits"
	"net/netip"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Helpers that Network Settings' network connection pages (`cr1000_lan`,
// `cr1000_wan`, `cr1000_ethernet`, `cr1000_coax`) and its IPv6 page (`cr1000_ipv6`)
// share.

// The data pages. Network (Home/Office), Ethernet, Coax and Broadband
// Connection Settings all edit cgi_net_connections.js; they also load
// cgi_owl.js, which holds none of their keys.
const (
	connPage     = "net_connections"
	connIPv6Page = "ipv6"
	connPortPage = "port_conf"
	connMACPage  = "wan_mac_clone"
)

// connMTUModes is the MTU select every connection page has (Network
// Settings' at [3333@9999], the others alike): Automatic, Automatic by DHCP
// and Manual, stored in <prefix>_mtu_enable.
var connMTUModes = map[string]string{"automatic": "0", "dhcp": "2", "manual": "1"}

// connMTUAttributes adds mtu_mode and mtu, for <prefix>_mtu_enable and
// <prefix>_mtu.
func connMTUAttributes(attrs map[string]schema.Attribute, prefix string) {
	attrs["mtu_mode"] = storedString("How the MTU is chosen (`"+prefix+"_mtu_enable`): "+quoted(enumNames(connMTUModes))+
		" (the page's Automatic, Automatic by DHCP and Manual).", stringvalidator.OneOf(enumNames(connMTUModes)...))
	attrs["mtu"] = storedInt64("The MTU (`"+prefix+"_mtu`), 68 to 1500. It goes with `mtu_mode = \"manual\"`, which "+
		"requires it, and is null in the other modes, where the page shows 1500 and doesn't write it.",
		int64validator.Between(68, 1500))
}

// connReadMTU reads mtu_mode, and mtu in manual mode.
func connReadMTU(p pages, prefix string) (types.String, types.Int64, error) {
	mode := p.enumValue(connPage, prefix+"_mtu_enable", connMTUModes)
	if mode.ValueString() != "manual" {
		return mode, types.Int64Null(), nil
	}
	mtu, err := p.int64Value(connPage, prefix+"_mtu")
	return mode, mtu, err
}

// connWriteMTU adds the MTU keys to a save, as each page's save sets them: in
// manual mode the value and then the mode, otherwise only the mode.
func connWriteMTU(c *changeSet, p pages, prefix string, mode types.String, mtu types.Int64) error {
	enableKey := prefix + "_mtu_enable"
	if connEffective(mode, p.enumValue(connPage, enableKey, connMTUModes).ValueString()) != "manual" {
		if connKnown(mtu) {
			return fmt.Errorf("the MTU (%s_mtu) takes effect only in manual mode: set mtu_mode = \"manual\" with it", prefix)
		}
		c.enum(connPage, enableKey, mode, connMTUModes)
		return nil
	}
	c.int64(connPage, prefix+"_mtu", mtu)
	c.enum(connPage, enableKey, mode, connMTUModes)
	return nil
}

// connValidateMTU mirrors the pages' check: a value, 68 to 1500, in manual
// mode only.
func connValidateMTU(mode types.String, mtu types.Int64, diags *diag.Diagnostics) {
	if !connKnown(mode) {
		return
	}
	if mode.ValueString() == "manual" && mtu.IsNull() {
		diags.AddAttributeError(path.Root("mtu"), "Missing MTU", "mtu_mode = \"manual\" requires mtu.")
	}
	if mode.ValueString() != "manual" && connKnown(mtu) {
		diags.AddAttributeError(path.Root("mtu"), "MTU without manual mode",
			"mtu goes with mtu_mode = \"manual\"; the router doesn't take it in another mode.")
	}
}

// connLeft reports whether a plan moves a mode away from its state's value to
// one not in keep. The values that exist only in the old mode then read as
// null, so the plan has them null too. validate refuses such a value
// configured with a mode that drops it, so only values carried over from state
// are changed.
func connLeft(plan, state types.String, keep ...string) bool {
	if !connKnown(plan) || !connKnown(state) || plan.Equal(state) {
		return false
	}
	return !slices.Contains(keep, plan.ValueString())
}

// connKnown reports whether a value is known and not null.
func connKnown(v interface {
	IsNull() bool
	IsUnknown() bool
}) bool {
	return !v.IsNull() && !v.IsUnknown()
}

// connEffective is what a page's form would hold: the plan's value when it's
// known, else the router's.
func connEffective(v types.String, router string) string {
	if connKnown(v) {
		return v.ValueString()
	}
	return router
}

// connStateString is a field of the prior state, or null while creating.
func connStateString[M any](state *M, f func(*M) types.String) types.String {
	if state == nil {
		return types.StringNull()
	}
	return f(state)
}

// connString reads a setting as null when it's empty or "0", as the IPv6 and
// broadband pages treat both as unset (InitItemData, [7307@43768]).
func connString(p pages, page, key string) types.String {
	v := p.value(page, key)
	if !p.has(page, key) || v == "" || v == "0" {
		return types.StringNull()
	}
	return types.StringValue(v)
}

// connSetIfPresent sets a companion key only where the page has it, as the
// interface's setCfg ignores a key its page doesn't define.
func connSetIfPresent(c *changeSet, p pages, page, key, v string) {
	if p.has(page, key) {
		c.set(page, key, v)
	}
}

// connFlag is "1" or "0".
func connFlag(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// Address checks.

// connIPv4 parses a dotted IPv4 address, as the pages' four octet inputs hold
// one (validIP, [app@42631]).
func connIPv4(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	return a, err == nil && a.Is4()
}

// connIPv6 parses an IPv6 address, as validIPv6Addr ([app@44165]) takes one.
func connIPv6(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	return a, err == nil && a.Is6() && a.Zone() == ""
}

// connMaskBits returns a subnet mask's length, and whether the pages' mask
// check (DZ, chunk 4683 module 2091) takes it: a first octet of 255, then
// contiguous ones.
func connMaskBits(s string) (int, bool) {
	a, ok := connIPv4(s)
	if !ok {
		return 0, false
	}
	b := a.As4()
	if b[0] != 255 {
		return 0, false
	}
	m := uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	n := bits.LeadingZeros32(^m)
	if m != ^uint32(0)<<(32-n) {
		return 0, false
	}
	return n, true
}

// connInSubnet reports whether ip lies in net/mask (RS, chunk 4683 module
// 2091).
func connInSubnet(ip, network, mask string) bool {
	a, ok1 := connIPv4(ip)
	n, ok2 := connIPv4(network)
	length, ok3 := connMaskBits(mask)
	if !ok1 || !ok2 || !ok3 {
		return false
	}
	pfx, err := n.Prefix(length)
	return err == nil && pfx.Contains(a)
}

// connIPv6Network is the network of addr/length as the IPv6 page writes
// ip6wan_staticPrefix ([7307@39863]): the address's first length bits,
// zero-filled, written by module 2091's M_, which leaves out leading zeros
// and shortens the first longest run of zero groups, even a run of one, to
// "::".
func connIPv6Network(addr string, length int) (string, error) {
	a, ok := connIPv6(addr)
	if !ok || length < 0 || length > 128 {
		return "", fmt.Errorf("%s/%d isn't an IPv6 address and prefix length", addr, length)
	}
	pfx, err := a.Prefix(length)
	if err != nil {
		return "", err
	}
	b := pfx.Addr().As16()
	groups := make([]string, 8)
	for i := range groups {
		groups[i] = fmt.Sprintf("%x", uint16(b[2*i])<<8|uint16(b[2*i+1]))
	}
	start, run, best, bestRun := -1, 0, -1, 0
	for i, g := range groups {
		if g != "0" {
			start, run = -1, 0
			continue
		}
		if start < 0 {
			start, run = i, 1
		} else {
			run++
		}
		if run > bestRun {
			best, bestRun = start, run
		}
	}
	var s strings.Builder
	for i := 0; i < len(groups); i++ {
		if i == best {
			s.WriteString("::")
			i += bestRun - 1
			continue
		}
		s.WriteString(groups[i])
		if i != len(groups)-1 && i+1 != best {
			s.WriteString(":")
		}
	}
	return fmt.Sprintf("%s/%d", s.String(), length), nil
}

// connCheck is a validator from a predicate. A secret's check names no
// value in its error.
type connCheck struct {
	what   string
	ok     func(string) bool
	secret bool
}

var _ validator.String = connCheck{}

func (v connCheck) Description(context.Context) string         { return "must be " + v.what }
func (v connCheck) MarkdownDescription(context.Context) string { return "must be " + v.what }

func (v connCheck) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if !connKnown(req.ConfigValue) || v.ok(req.ConfigValue.ValueString()) {
		return
	}
	if v.secret {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", "The value isn't valid: it must be "+v.what+".")
		return
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
		fmt.Sprintf("%q isn't valid: it must be %s.", req.ConfigValue.ValueString(), v.what))
}

func connIPv4Validator() validator.String {
	return connCheck{what: "a dotted IPv4 address", ok: func(s string) bool { _, ok := connIPv4(s); return ok }}
}

func connIPv6Validator() validator.String {
	return connCheck{what: "an IPv6 address", ok: func(s string) bool { _, ok := connIPv6(s); return ok }}
}

// connMaskValidator takes masks from 255.0.0.0 to maxBits ones.
func connMaskValidator(maxBits int) validator.String {
	return connCheck{what: fmt.Sprintf("a subnet mask from 255.0.0.0 to /%d, contiguous ones", maxBits), ok: func(s string) bool {
		n, ok := connMaskBits(s)
		return ok && n <= maxBits
	}}
}

// connIPv6PrefixValidator takes addr/length with length in [minLen, maxLen].
func connIPv6PrefixValidator(minLen, maxLen int) validator.String {
	return connCheck{what: fmt.Sprintf("an IPv6 address and prefix length from %d to %d, as addr/len", minLen, maxLen),
		ok: func(s string) bool {
			_, n, ok := connIPv6Prefix(s)
			return ok && n >= minLen && n <= maxLen
		}}
}

// connIPv6Prefix splits addr/length.
func connIPv6Prefix(s string) (string, int, bool) {
	addr, length, found := strings.Cut(s, "/")
	if !found {
		return "", 0, false
	}
	if _, ok := connIPv6(addr); !ok {
		return "", 0, false
	}
	n := 0
	if length == "" || len(length) > 3 {
		return "", 0, false
	}
	for _, r := range length {
		if r < '0' || r > '9' {
			return "", 0, false
		}
		n = n*10 + int(r-'0')
	}
	return addr, n, true
}

// DNS server lists, stored as "<dns1>|<dns2>".

// connSplitDNS reads a "|"-joined pair as a list without its empty halves.
func connSplitDNS(v string) []string {
	out := []string{}
	if v == "0" {
		return out
	}
	for _, s := range strings.Split(v, "|") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// connDNSList is a list attribute's value from a stored pair.
func connDNSList(v string) types.List {
	elems := []attr.Value{}
	for _, s := range connSplitDNS(v) {
		elems = append(elems, types.StringValue(s))
	}
	return types.ListValueMust(types.StringType, elems)
}

// connDNSValues returns a list attribute's strings, and whether it's known.
func connDNSValues(l types.List) ([]string, bool) {
	if !connKnown(l) {
		return nil, false
	}
	var out []string
	for _, e := range l.Elements() {
		s, ok := e.(types.String)
		if !ok || !connKnown(s) {
			return nil, false
		}
		out = append(out, s.ValueString())
	}
	return out, true
}

// connDNSAttribute is a list of up to two DNS servers.
func connDNSAttribute(description string, each validator.String) schema.ListAttribute {
	return schema.ListAttribute{
		MarkdownDescription: description,
		ElementType:         types.StringType,
		Optional:            true,
		Computed:            true,
		Validators:          []validator.List{listvalidator.SizeAtMost(2), listvalidator.ValueStringsAre(each)},
		PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()},
	}
}
