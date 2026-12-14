// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Helpers shared by Network Settings' resources: a page's store of slot
// settings as the interface edits it, the diff of a slot table against a
// plan, the address checks the pages make, and a reader for the JavaScript
// array literals some pages hold for the interface to eval.

// A slotStore is a data page's settings as the interface's store holds them
// while a page edits slots (<key><n> settings): set is its setCfg, which
// ignores a key the page doesn't define, and changes is its diffCfg, the keys
// whose value differs from the router's. Pages that shift slots read what
// they move from the store, so a slotStore reproduces their shifts exactly.
type slotStore struct {
	p     pages
	page  string
	base  map[string]string // the router's values, as of the last changes
	vals  map[string]string // the store's values for each key set
	order []string          // keys in the order first set
}

func newSlotStore(p pages, page string) *slotStore {
	return &slotStore{p: p, page: page, base: map[string]string{}, vals: map[string]string{}}
}

// has reports whether the page defines key.
func (s *slotStore) has(key string) bool { return s.p.has(s.page, key) }

// get is the store's value of key, as the interface's getCfg: "" when the
// page doesn't define it.
func (s *slotStore) get(key string) string {
	if v, ok := s.vals[key]; ok {
		return v
	}
	return s.p.value(s.page, key)
}

// set is the interface's setCfg: it changes a key the page defines, and
// ignores any other.
func (s *slotStore) set(key, v string) {
	if !s.has(key) {
		return
	}
	if _, ok := s.vals[key]; !ok {
		s.order = append(s.order, key)
	}
	s.vals[key] = v
}

// changes returns the keys whose value differs from the router's, in the
// order first set, and takes them as the router's, so that the next write of
// a chain sends only what it changes in turn, as the page does after
// reloading its data page.
func (s *slotStore) changes() []client.Change {
	var out []client.Change
	for _, k := range s.order {
		v := s.vals[k]
		was, ok := s.base[k]
		if !ok {
			was = s.p.value(s.page, k)
		}
		if v != was {
			out = append(out, client.Change{Page: s.page, Key: k, Value: v})
		}
		s.base[k] = v
	}
	return out
}

// slotKey is a slot's key: prefix followed by the slot number.
func slotKey(prefix string, n int) string { return prefix + strconv.Itoa(n) }

// A slotRow is one row of a slot table: the slot it is in, and its value.
type slotRow[V comparable] struct {
	slot  int
	value V
}

// diffSlots matches a slot table's rows against the planned values, which
// hold no duplicates: each planned value keeps the first row that holds it.
// removed are the other rows, duplicates of a kept row included, in slot
// order; added are the planned values no row holds, in the order given.
func diffSlots[V comparable](rows []slotRow[V], want []V) (removed []slotRow[V], added []V) {
	wanted := map[V]bool{}
	for _, v := range want {
		wanted[v] = true
	}
	kept := map[V]bool{}
	for _, r := range rows {
		if wanted[r.value] && !kept[r.value] {
			kept[r.value] = true
			continue
		}
		removed = append(removed, r)
	}
	for _, v := range want {
		if !kept[v] {
			added = append(added, v)
		}
	}
	return removed, added
}

// uniqueValues drops repeated values, keeping the first, for a set: the
// router may hold one value in several slots.
func uniqueValues[V comparable](vs []V) []V {
	seen := map[V]bool{}
	var out []V
	for _, v := range vs {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// storedStringSet is an optional set of strings left as the router has it
// when unset.
func storedStringSet(description string, validators ...validator.Set) schema.SetAttribute {
	return schema.SetAttribute{
		MarkdownDescription: description,
		ElementType:         types.StringType,
		Optional:            true,
		Computed:            true,
		Validators:          validators,
		PlanModifiers:       []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
	}
}

// stringSet is a set of strings, sorted for determinism.
func stringSet(values []string) types.Set {
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	elems := make([]types.String, len(sorted))
	for i, v := range sorted {
		elems[i] = types.StringValue(v)
	}
	s, _ := types.SetValueFrom(context.Background(), types.StringType, elems)
	return s
}

// setStrings is a known set's strings, sorted, or nil when the set is null
// or unknown.
func setStrings(s types.Set) []string {
	if s.IsNull() || s.IsUnknown() {
		return nil
	}
	var out []string
	for _, e := range s.Elements() {
		if v, ok := e.(types.String); ok && !v.IsNull() && !v.IsUnknown() {
			out = append(out, v.ValueString())
		}
	}
	sort.Strings(out)
	return out
}

// A stringCheck is a validator from a function, which returns why a value
// isn't valid. Its messages name addresses and names, never secrets.
type stringCheck struct {
	description string
	check       func(string) error
}

func (v stringCheck) Description(context.Context) string         { return v.description }
func (v stringCheck) MarkdownDescription(context.Context) string { return v.description }

func (v stringCheck) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if err := v.check(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", err.Error())
	}
}

// parseIPv4 parses an IPv4 address written as the pages write one: four
// decimal octets without leading zeros.
func parseIPv4(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.String() != s {
		return netip.Addr{}, fmt.Errorf("%q is not an IPv4 address written as a.b.c.d", s)
	}
	return a, nil
}

// checkIPv6 checks an IPv6 address is in its canonical form (RFC 5952), as
// the router keeps what it is given and compares addresses as text.
func checkIPv6(s string) error {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is6() || a.Zone() != "" {
		return fmt.Errorf("%q is not an IPv6 address", s)
	}
	if a.String() != s {
		return fmt.Errorf("%q is not in canonical form (RFC 5952): write %s", s, a)
	}
	return nil
}

// parsePrefix parses addr/len for an address family, with the length in
// [lo, hi], keeping host bits as written, as the router does.
func parsePrefix(s string, v6 bool, lo, hi int) (netip.Prefix, error) {
	i := strings.LastIndexByte(s, '/')
	if i < 0 {
		return netip.Prefix{}, fmt.Errorf("%q is not written as address/length", s)
	}
	var err error
	if v6 {
		err = checkIPv6(s[:i])
	} else {
		_, err = parseIPv4(s[:i])
	}
	if err != nil {
		return netip.Prefix{}, err
	}
	p, prefixErr := netip.ParsePrefix(s)
	if prefixErr != nil || p.String() != s {
		return netip.Prefix{}, fmt.Errorf("%q is not written as address/length", s)
	}
	if p.Bits() < lo || p.Bits() > hi {
		return netip.Prefix{}, fmt.Errorf("%q: the length must be %d to %d", s, lo, hi)
	}
	return p, nil
}

func ipv4Check(description string, extra func(netip.Addr) error) stringCheck {
	return stringCheck{description: description, check: func(s string) error {
		a, err := parseIPv4(s)
		if err != nil || extra == nil {
			return err
		}
		return extra(a)
	}}
}

// lastOctet is an IPv4 address's last octet.
func lastOctet(a netip.Addr) int { b := a.As4(); return int(b[3]) }

// dottedMask is a prefix length's IPv4 netmask, as the interface's
// CIDRToNetmask writes it.
func dottedMask(bits int) string {
	var m [4]byte
	for i := range 4 {
		n := min(max(bits-8*i, 0), 8)
		m[i] = byte(0xff << (8 - n))
	}
	return netip.AddrFrom4(m).String()
}

// inLAN reports whether a is inside the LAN, lan_ip/lan_mask, as the
// interface's RS checks it. It is true when the page holds no usable LAN, so
// that the router is left to decide.
func inLAN(p pages, page string, a netip.Addr) bool {
	ip, err := parseIPv4(p.value(page, "lan_ip"))
	if err != nil {
		return true
	}
	mask, err := parseIPv4(p.value(page, "lan_mask"))
	if err != nil {
		return true
	}
	m, x, y := mask.As4(), ip.As4(), a.As4()
	for i := range 4 {
		if x[i]&m[i] != y[i]&m[i] {
			return false
		}
	}
	return true
}

// jsTable reads a page's read-only value that the interface evals into an
// array of rows, such as cgi_routing.js's routes6_Table: either a string
// holding a JavaScript array literal, as the router writes it, or an array.
// Every scalar reads as a string. A page without the value reads as no rows.
func jsTable(p pages, page, key string) ([][]string, error) {
	pg, ok := p[page]
	if !ok {
		return nil, fmt.Errorf("cgi_%s.js wasn't read", page)
	}
	raw, ok := pg.ROD[key]
	if !ok {
		return nil, nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("cgi_%s.js: %s: %w", page, key, err)
	}
	if src, ok := v.(string); ok {
		if strings.TrimSpace(src) == "" {
			return nil, nil
		}
		parsed, err := parseJSArray(src)
		if err != nil {
			return nil, fmt.Errorf("cgi_%s.js: %s: %w", page, key, err)
		}
		v = parsed
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("cgi_%s.js: %s is not an array", page, key)
	}
	rows := make([][]string, 0, len(list))
	for _, item := range list {
		cells, ok := item.([]any)
		if !ok {
			return nil, fmt.Errorf("cgi_%s.js: %s holds a row that is not an array", page, key)
		}
		row := make([]string, len(cells))
		for i, c := range cells {
			if s, ok := c.(string); ok {
				row[i] = s
			} else {
				row[i] = fmt.Sprint(c)
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// parseJSArray parses a JavaScript array literal of strings, bare scalars and
// nested arrays, as the router writes the tables the interface evals: single-
// or double-quoted strings, and a comma allowed before a closing bracket.
func parseJSArray(src string) (any, error) {
	j := jsParser{src: src}
	v, err := j.value()
	if err != nil {
		return nil, err
	}
	if j.skip(); j.pos != len(j.src) {
		return nil, fmt.Errorf("unexpected text at offset %d", j.pos)
	}
	if _, ok := v.([]any); !ok {
		return nil, errors.New("not an array")
	}
	return v, nil
}

type jsParser struct {
	src string
	pos int
}

func (j *jsParser) skip() {
	for j.pos < len(j.src) && strings.ContainsRune(" \t\r\n", rune(j.src[j.pos])) {
		j.pos++
	}
}

func (j *jsParser) value() (any, error) {
	j.skip()
	if j.pos >= len(j.src) {
		return nil, errors.New("the literal ends early")
	}
	switch c := j.src[j.pos]; c {
	case '[':
		return j.array()
	case '\'', '"':
		return j.str(c)
	default:
		start := j.pos
		for j.pos < len(j.src) && !strings.ContainsRune(",] \t\r\n", rune(j.src[j.pos])) {
			j.pos++
		}
		lexeme := j.src[start:j.pos]
		if lexeme == "" {
			return nil, fmt.Errorf("an empty element at offset %d", start)
		}
		return lexeme, nil
	}
}

func (j *jsParser) array() (any, error) {
	j.pos++ // [
	out := []any{}
	for {
		j.skip()
		if j.pos < len(j.src) && j.src[j.pos] == ']' {
			j.pos++
			return out, nil
		}
		v, err := j.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		j.skip()
		if j.pos >= len(j.src) {
			return nil, errors.New("an array doesn't end")
		}
		switch j.src[j.pos] {
		case ',':
			j.pos++
		case ']':
			j.pos++
			return out, nil
		default:
			return nil, fmt.Errorf("expected , or ] at offset %d", j.pos)
		}
	}
}

func (j *jsParser) str(q byte) (any, error) {
	var b strings.Builder
	for j.pos++; j.pos < len(j.src); j.pos++ {
		c := j.src[j.pos]
		switch {
		case c == q:
			j.pos++
			return b.String(), nil
		case c == '\\' && j.pos+1 < len(j.src):
			j.pos++
			switch e := j.src[j.pos]; e {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			default:
				b.WriteByte(e)
			}
		default:
			b.WriteByte(c)
		}
	}
	return nil, errors.New("a string doesn't end")
}
