// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"net/netip"
	"testing"
)

func TestWithPrefix(t *testing.T) {
	got := withPrefix(netip.MustParseAddr("2001:db8:0:1aa:be24:11ff:fe0b:769e"), netip.MustParsePrefix("2001:db8:0:200::/56"))
	if want := netip.MustParseAddr("2001:db8:0:2aa:be24:11ff:fe0b:769e"); got != want {
		t.Errorf("withPrefix = %s, want %s", got, want)
	}
}

// After a rotation, a stale pinhole moves into the new prefix keeping its
// subnet ID and interface ID; one already in it, and one on a ULA, stay; a
// second run moves nothing; and without a delegated prefix nothing moves.
func TestFollowDelegatedPrefix(t *testing.T) {
	f := rulesTableFake("pinholerule", []map[string]any{
		{"id": 6, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:db8:0:100:be24:11ff:fe0b:769e", "port_rule_id": 47, "schedule_rule_id": 0},
		{"id": 7, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "2001:db8:0:200::7", "port_rule_id": 50, "schedule_rule_id": 0},
		{"id": 8, "enable": 1, "publicIP": "-1", "publicDomain": "", "privateIP": "fd00::8", "port_rule_id": 50, "schedule_rule_id": 0},
	},
		map[string]any{"id": 47, "name": "", "description": "", "used": 1, "ports": []any{rulesItem(49, 1, 0, "", 1, "2022", "")}},
		map[string]any{"id": 50, "name": "", "description": "", "used": 2, "ports": []any{rulesItem(52, 8, 0, "", 1, "443", "")}},
	)
	f.r.Set(connIPv6Page, "ipv6_wan_prefix", "2001:db8:0:200::")
	c := f.r.Start(t)
	ctx := context.Background()

	moved, err := FollowDelegatedPrefix(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 1 || moved[0].ID != "6" || moved[0].To.String() != "2001:db8:0:200:be24:11ff:fe0b:769e" {
		t.Fatalf("moved %+v", moved)
	}
	func() {
		defer f.r.Lock()()
		body, _ := f.r.DB[len(f.r.DB)-1]["body"].([]any)
		e, _ := body[0].(map[string]any)
		if len(body) != 1 || e["type"] != "update" || e["port_rule_id"] == nil || e["ports"] == nil {
			t.Errorf("the move sent %v", body)
		}
	}()
	if moved, err = FollowDelegatedPrefix(ctx, c); err != nil || len(moved) != 0 {
		t.Errorf("a second run moved %+v, %v", moved, err)
	}
	f.r.Set(connIPv6Page, "ipv6_wan_prefix", "")
	if moved, err = FollowDelegatedPrefix(ctx, c); err != nil || len(moved) != 0 {
		t.Errorf("without a prefix it moved %+v, %v", moved, err)
	}
	if n := f.r.OpenSessions(); n != 0 {
		t.Errorf("%d sessions left signed in", n)
	}
}
