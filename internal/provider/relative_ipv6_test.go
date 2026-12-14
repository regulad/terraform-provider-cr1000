// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"net/netip"
	"testing"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// pageOf is a data page holding settings.
func pageOf(cfg map[string]string) *client.Page {
	p := &client.Page{Cfg: map[string]client.Cfg{}}
	for k, v := range cfg {
		p.Cfg[k] = client.Cfg{Value: v}
	}
	return p
}

func TestComposeAndSplitAddress(t *testing.T) {
	prefix := netip.MustParsePrefix("2001:db8:0:100::/56")
	for _, c := range []struct{ subnet, interfaceID, want string }{
		{"00", "be24:11ff:fe0b:769e", "2001:db8:0:100:be24:11ff:fe0b:769e"},
		{"0a", "0:0:0:1", "2001:db8:0:10a::1"},
		{"ff", "1:2:3:4", "2001:db8:0:1ff:1:2:3:4"},
	} {
		addr, err := composeAddress(prefix, c.subnet, c.interfaceID)
		if err != nil || addr.String() != c.want {
			t.Errorf("composeAddress(%s, %s) = %v, %v; want %s", c.subnet, c.interfaceID, addr, err, c.want)
			continue
		}
		subnet, interfaceID, ok := splitAddress(prefix, addr.String())
		if !ok || subnet != c.subnet || interfaceID != c.interfaceID {
			t.Errorf("splitAddress(%s) = %s, %s, %v; want %s, %s", addr, subnet, interfaceID, ok, c.subnet, c.interfaceID)
		}
	}
	for _, c := range []struct{ subnet, interfaceID string }{
		{"100", "0:0:0:1"},            // too wide for a /56
		{"00", "be24:11ff:fe0b"},      // three groups
		{"00", "be24:11ff:fe0b:069e"}, // a leading zero
		{"0G", "0:0:0:1"},             // not hexadecimal
	} {
		if _, err := composeAddress(prefix, c.subnet, c.interfaceID); err == nil {
			t.Errorf("composeAddress(%s, %s) took it", c.subnet, c.interfaceID)
		}
	}
	if _, _, ok := splitAddress(prefix, "2001:db8:1:100::1"); ok {
		t.Error("splitAddress took an address outside the prefix")
	}
}

// The delegated prefix reads with its host bits cleared, and as nothing when
// the router reports none.
func TestDelegatedPrefix(t *testing.T) {
	for _, c := range []struct{ addr, length, want string }{
		{"2001:db8:0:100::", "56", "2001:db8:0:100::/56"},
		{"2001:db8:0:1a5::1", "56", "2001:db8:0:100::/56"},
		{"", "56", ""},
		{"0", "0", ""},
		{"::", "56", ""},
		{"not an address", "56", ""},
	} {
		p := pages{connIPv6Page: pageOf(map[string]string{"ipv6_wan_prefix": c.addr, "ipv6_wan_prefix_len": c.length})}
		got, ok := delegatedPrefix(p)
		if c.want == "" && ok || c.want != "" && got.String() != c.want {
			t.Errorf("delegatedPrefix(%q, %q) = %v, %v; want %q", c.addr, c.length, got, ok, c.want)
		}
	}
}
