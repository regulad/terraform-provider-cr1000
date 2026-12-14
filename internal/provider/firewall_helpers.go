// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Helpers the Security & Firewall resources share: decoders for the rule
// tables' loosely typed JSON, and the interface's validators.

// fwText is a value the router writes as a string, a number or null, read as
// its text: rule tables hold ids and flags either way ("1" or 1), and the
// interface compares them loosely.
type fwText string

func (t *fwText) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	switch {
	case bytes.Equal(b, []byte("null")):
		*t = ""
	case len(b) > 0 && b[0] == '"':
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = fwText(s)
	default:
		*t = fwText(b)
	}
	return nil
}

// fwID is a router-assigned id as a request carries it: a JSON number when it
// reads as one, as the router writes ids, else the text.
func fwID(t fwText) any {
	if _, err := strconv.ParseInt(string(t), 10, 64); err == nil {
		return json.Number(t)
	}
	return string(t)
}

// fwIDLess orders ids numerically where both are numbers, so that rows are
// handled in the order the router made them.
func fwIDLess(a, b fwText) bool {
	x, errA := strconv.ParseInt(string(a), 10, 64)
	y, errB := strconv.ParseInt(string(b), 10, 64)
	if errA == nil && errB == nil {
		return x < y
	}
	return a < b
}

// fwIPv4Core is the interface's validIP (app.js@42631) without its anchors:
// a dotted quad of 0 to 255.
const fwIPv4Core = `(25[0-5]|2[0-4][0-9]|[01]?[0-9][0-9]?)\.(25[0-5]|2[0-4][0-9]|[01]?[0-9][0-9]?)\.(25[0-5]|2[0-4][0-9]|[01]?[0-9][0-9]?)\.(25[0-5]|2[0-4][0-9]|[01]?[0-9][0-9]?)`

var fwIPv4Pattern = regexp.MustCompile(`^` + fwIPv4Core + `$`)

func fwIPv4Validator() validator.String {
	return stringvalidator.RegexMatches(fwIPv4Pattern, "must be an IPv4 address")
}

// fwParseIPv4 parses an address fwIPv4Pattern accepts, which may have
// leading zeros netip refuses.
func fwParseIPv4(s string) (netip.Addr, bool) {
	if !fwIPv4Pattern.MatchString(s) {
		return netip.Addr{}, false
	}
	var b [4]byte
	for i, part := range strings.Split(s, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return netip.Addr{}, false
		}
		b[i] = byte(n)
	}
	return netip.AddrFrom4(b), true
}

// fwMACLower is a MAC address as the router's device list (owl's
// known_device_list) writes it, which the pages that pick a device send.
var fwMACLower = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

// fwMACUpper is a MAC address as the Network Objects page writes it, upper
// case.
var fwMACUpper = regexp.MustCompile(`^([0-9A-F]{2}:){5}[0-9A-F]{2}$`)

// fwFunc is a string validator from a function returning what is wrong, or
// "".
type fwFunc struct {
	desc  string
	check func(string) string
}

func (v fwFunc) Description(context.Context) string         { return v.desc }
func (v fwFunc) MarkdownDescription(context.Context) string { return v.desc }

func (v fwFunc) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if msg := v.check(req.ConfigValue.ValueString()); msg != "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", msg)
	}
}

// fwKnown reports whether a value is neither null nor unknown.
func fwKnown(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

// fwStrings returns a known set's or list's strings, sorted, and whether it
// was known.
func fwStrings(v attr.Value) ([]string, bool) {
	var elems []attr.Value
	switch t := v.(type) {
	case types.Set:
		if !fwKnown(t) {
			return nil, false
		}
		elems = t.Elements()
	case types.List:
		if !fwKnown(t) {
			return nil, false
		}
		elems = t.Elements()
	default:
		return nil, false
	}
	out := make([]string, 0, len(elems))
	for _, e := range elems {
		s, ok := e.(types.String)
		if !ok || !fwKnown(s) {
			return nil, false
		}
		out = append(out, s.ValueString())
	}
	sort.Strings(out)
	return out, true
}

// fwStringSet is a set of strings, never null.
func fwStringSet(values []string) types.Set {
	elems := make([]attr.Value, 0, len(values))
	for _, v := range values {
		elems = append(elems, types.StringValue(v))
	}
	return types.SetValueMust(types.StringType, elems)
}
