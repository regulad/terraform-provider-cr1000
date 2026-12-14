// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The router never moves a pinhole when the prefix Verizon delegates changes
// (relative_ipv6.go), so between applies a pinhole's host drops out of the
// prefix until something rewrites it. FollowDelegatedPrefix is that
// something, for cmd/cr1000-pinholes: it rewrites only the prefix part of
// each address left outside the router's current delegated prefix, keeping
// the subnet ID and interface ID, as cr1000_pinholes would compose them, so
// that the next plan stays empty.

// A MovedPinhole is a pinhole FollowDelegatedPrefix moved.
type MovedPinhole struct {
	ID       string
	From, To netip.Addr
}

// globalUnicast is 2000::/3, the addresses a delegated prefix comes from.
var globalUnicast = netip.MustParsePrefix("2000::/3")

// FollowDelegatedPrefix signs in, moves each pinhole whose internal address is
// a global address outside the router's delegated prefix into the prefix, in
// one db.cgi edit as the pinholes page sends it, reads them back, and signs
// out. With no delegated prefix, such as while the WAN is down, it moves
// nothing.
func FollowDelegatedPrefix(ctx context.Context, c *client.Client) (moved []MovedPinhole, err error) {
	s, err := c.Open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := s.Close(ctx); closeErr != nil && err == nil {
			err = fmt.Errorf("signing out: %w", closeErr)
		}
	}()
	p, err := readPages(ctx, s, []string{pinholesPage, connIPv6Page})
	if err != nil {
		return nil, err
	}
	prefix, ok := delegatedPrefix(p)
	if !ok {
		return nil, nil
	}
	rows, err := pinholeRows(p)
	if err != nil {
		return nil, err
	}
	t, err := rulesReadPortRules(p, pinholesPage)
	if err != nil {
		return nil, err
	}
	sched, err := rulesReadSchedules(p, pinholesPage)
	if err != nil {
		return nil, err
	}
	var body []map[string]any
	for _, r := range rows {
		from, err := netip.ParseAddr(r.PrivateIP)
		if err != nil || !from.Is6() || !globalUnicast.Contains(from) || prefix.Contains(from) {
			continue
		}
		to := withPrefix(from, prefix)
		v := pinholeViewOf(r, t, sched)
		v.addr = to.String()
		// The update cr1000_pinholes sends for a changed pinhole.
		e, err := pinholeElement("update", v, t, sched)
		if err != nil {
			return nil, fmt.Errorf("pinhole %s: %w", string(r.ID), err)
		}
		e["id"] = r.ID.num()
		if v.spec.Service == "" {
			e["port_rule_id"] = r.PortRuleID.num()
		}
		body = append(body, e)
		moved = append(moved, MovedPinhole{ID: string(r.ID), From: from, To: to})
	}
	if len(body) == 0 {
		return nil, nil
	}
	if err := s.Write(ctx, client.Write{DB: rulesEdit("pinholerule", body)}); err != nil {
		return nil, err
	}
	// The router answers nothing readable: read the pinholes back.
	back, err := readPages(ctx, s, []string{pinholesPage})
	if err != nil {
		return nil, err
	}
	rows, err = pinholeRows(back)
	if err != nil {
		return nil, err
	}
	at := map[string]string{}
	for _, r := range rows {
		at[string(r.ID)] = r.PrivateIP
	}
	var errs []error
	for _, m := range moved {
		if got, err := netip.ParseAddr(at[m.ID]); err != nil || got != m.To {
			errs = append(errs, fmt.Errorf("pinhole %s holds %q after the write, not %s", m.ID, at[m.ID], m.To))
		}
	}
	return moved, errors.Join(errs...)
}

// withPrefix is addr with its first prefix.Bits() bits replaced by prefix's.
func withPrefix(addr netip.Addr, prefix netip.Prefix) netip.Addr {
	a, n := addr.As16(), prefix.Addr().As16()
	hi, lo := binary.BigEndian.Uint64(a[:8]), binary.BigEndian.Uint64(a[8:])
	prefixHi, prefixLo := binary.BigEndian.Uint64(n[:8]), binary.BigEndian.Uint64(n[8:])
	bits := prefix.Bits()
	mask := func(keep int) uint64 { // the first keep bits of 64
		switch {
		case keep <= 0:
			return 0
		case keep >= 64:
			return ^uint64(0)
		}
		return ^uint64(0) << (64 - keep)
	}
	hiMask, loMask := mask(bits), mask(bits-64)
	hi = hi&^hiMask | prefixHi&hiMask
	lo = lo&^loMask | prefixLo&loMask
	binary.BigEndian.PutUint64(a[:8], hi)
	binary.BigEndian.PutUint64(a[8:], lo)
	return netip.AddrFrom16(a)
}
