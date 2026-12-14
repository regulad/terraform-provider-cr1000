// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// A router's IPv6 addresses inside the prefix Verizon delegates rotate with
// it, and its firmware never rewrites them: an address it stores keeps the
// old prefix (rules spec, and a static analysis of the CR1000A firmware's
// arc_firewallv6 and libcosmos). So a resource may name such an address
// relative to the prefix, as a subnet ID and an interface ID, which the
// provider composes with the prefix the router holds at each apply, and
// which neither configuration nor state ever holds whole.

// delegatedPrefix is the prefix the router holds by DHCPv6 prefix delegation,
// cgi_ipv6.js's ipv6_wan_prefix and ipv6_wan_prefix_len, with its host bits
// cleared; false when it holds none ("", "0" or "::").
func delegatedPrefix(p pages) (netip.Prefix, bool) {
	return statusPrefix(p, connIPv6Page, "ipv6_wan_prefix", "ipv6_wan_prefix_len")
}

// statusPrefix is a prefix a page reports in an address key and a length key.
func statusPrefix(p pages, page, addrKey, lenKey string) (netip.Prefix, bool) {
	addr := strings.TrimSpace(p.value(page, addrKey))
	length := strings.TrimSpace(p.value(page, lenKey))
	if addr == "" || addr == "0" || length == "" || length == "0" {
		return netip.Prefix{}, false
	}
	prefix, err := netip.ParsePrefix(addr + "/" + length)
	if err != nil || prefix.Addr().IsUnspecified() || !prefix.Addr().Is6() || prefix.Bits() > 64 {
		return netip.Prefix{}, false
	}
	return prefix.Masked(), true
}

// interfaceIDPattern is an interface ID's canonical form: the address's low 64
// bits as four groups of lower-case hexadecimal without leading zeros.
var interfaceIDPattern = regexp.MustCompile(`^(0|[1-9a-f][0-9a-f]{0,3})(:(0|[1-9a-f][0-9a-f]{0,3})){3}$`)

// subnetIDPattern is a subnet ID's form: lower-case hexadecimal.
var subnetIDPattern = regexp.MustCompile(`^[0-9a-f]{1,16}$`)

// subnetWidth is how many hexadecimal digits a subnet ID of a prefix takes:
// the bits between the prefix and the interface ID, rounded up.
func subnetWidth(prefix netip.Prefix) int { return (64 - prefix.Bits() + 3) / 4 }

// composeAddress joins a prefix, a subnet ID and an interface ID into an
// address.
func composeAddress(prefix netip.Prefix, subnetID, interfaceID string) (netip.Addr, error) {
	if !subnetIDPattern.MatchString(subnetID) {
		return netip.Addr{}, fmt.Errorf("subnet ID %q isn't hexadecimal", subnetID)
	}
	if !interfaceIDPattern.MatchString(interfaceID) {
		return netip.Addr{}, fmt.Errorf("interface ID %q isn't four groups of hexadecimal, as in be24:11ff:fe0b:769e", interfaceID)
	}
	free := 64 - prefix.Bits()
	subnet, err := strconv.ParseUint(subnetID, 16, 64)
	if err != nil || (free < 64 && subnet >= 1<<free) {
		return netip.Addr{}, fmt.Errorf("subnet ID %q doesn't fit the %d bits between the delegated /%d and the interface ID",
			subnetID, free, prefix.Bits())
	}
	b := prefix.Addr().As16()
	hi := binary.BigEndian.Uint64(b[:8]) | subnet
	var lo uint64
	for _, g := range strings.Split(interfaceID, ":") {
		v, _ := strconv.ParseUint(g, 16, 16)
		lo = lo<<16 | v
	}
	binary.BigEndian.PutUint64(b[:8], hi)
	binary.BigEndian.PutUint64(b[8:], lo)
	return netip.AddrFrom16(b), nil
}

// splitAddress returns an address's subnet ID and interface ID relative to a
// prefix, and false when the prefix doesn't hold it.
func splitAddress(prefix netip.Prefix, text string) (subnetID, interfaceID string, ok bool) {
	addr, err := netip.ParseAddr(text)
	if err != nil || !addr.Is6() || addr.Is4In6() || !prefix.Contains(addr) {
		return "", "", false
	}
	b := addr.As16()
	hi, lo := binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:])
	free := 64 - prefix.Bits()
	var subnet uint64
	if free > 0 {
		subnet = hi & (1<<free - 1)
	}
	groups := make([]string, 4)
	for i := range groups {
		groups[i] = strconv.FormatUint(lo>>(48-16*i)&0xffff, 16)
	}
	return fmt.Sprintf("%0*x", subnetWidth(prefix), subnet), strings.Join(groups, ":"), true
}
