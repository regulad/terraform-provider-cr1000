// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// connExpect returns a check that the fake router took exactly want, in order,
// since the previous such check of the test.
func connExpect(t *testing.T, r *fakerouter.Router, seen *int, want ...fakerouter.Form) resource.TestCheckFunc {
	t.Helper()
	return func(*tfstate.State) error {
		defer r.Lock()()
		got := r.Forms[*seen:]
		*seen = len(r.Forms)
		if len(got) == 0 && len(want) == 0 {
			return nil
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the router took\n%s\nwhere the test expected\n%s", connShowForms(got), connShowForms(want))
		}
		return nil
	}
}

// connShowForms prints forms with any password's value hidden.
func connShowForms(forms []fakerouter.Form) string {
	var b strings.Builder
	for _, f := range forms {
		set := maps.Clone(f.Set)
		for k := range set {
			if strings.Contains(k, "password") {
				set[k] = "(hidden)"
			}
		}
		fmt.Fprintf(&b, "  action %q, params %q, set %v\n", f.Action, f.Params, set)
	}
	if b.Len() == 0 {
		return "  nothing"
	}
	return b.String()
}

// connSet sets keys on a page of the fake router.
func connSet(r *fakerouter.Router, page string, kv map[string]string) {
	for k, v := range kv {
		r.Set(page, k, v)
	}
}

func TestConnMaskBits(t *testing.T) {
	for mask, want := range map[string]int{
		"255.0.0.0": 8, "255.255.240.0": 20, "255.255.255.252": 30, "255.255.255.255": 32,
		"0.0.0.0": -1, "255.0.255.0": -1, "255.255.255.253": -1, "254.0.0.0": -1, "10.0.0.1": -1, "nope": -1,
	} {
		n, ok := connMaskBits(mask)
		if !ok {
			n = -1
		}
		if n != want {
			t.Errorf("connMaskBits(%q) = %d, want %d", mask, n, want)
		}
	}
}

// connIPv6Network writes prefixes as module 2091's M_ does: a lone zero group
// is shortened too, and the first of equal runs.
func TestConnIPv6Network(t *testing.T) {
	for _, c := range []struct {
		addr string
		len  int
		want string
	}{
		{"2001:db8:1:2:3:4:5:6", 64, "2001:db8:1:2::/64"},
		{"2001:db8:0:1:1:1:1:1", 128, "2001:db8::1:1:1:1:1/128"},
		{"2001:db8:aaaa::1", 48, "2001:db8:aaaa::/48"},
		{"2001:0:0:1:0:0:1:1", 128, "2001::1:0:0:1:1/128"},
		{"::1", 128, "::1/128"},
		{"2001:db8::1", 0, "::/0"},
	} {
		got, err := connIPv6Network(c.addr, c.len)
		if err != nil || got != c.want {
			t.Errorf("connIPv6Network(%q, %d) = %q, %v; want %q", c.addr, c.len, got, err, c.want)
		}
	}
}
