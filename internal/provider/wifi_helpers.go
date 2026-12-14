// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Helpers the Wi-Fi menu's resources share: `cr1000_wifi`, `cr1000_wifi_radio`,
// `cr1000_wifi_wps` and `cr1000_wifi_qos`.

// A wifiBand is one of the router's Wi-Fi bands, as its keys name it.
type wifiBand struct {
	attr   string // the attribute that holds the band's settings
	label  string // as the pages name the band
	suffix string // the suffix of the band's keys
	bit    int    // the band's bit in ui_wireless_singleradio's action_params
	mtu    string // the prefix of the band's keys on cgi_net_connections.js
}

var (
	wifiBand24 = wifiBand{attr: "band_24ghz", label: "2.4 GHz", suffix: "24G", bit: 1, mtu: "24g"}
	wifiBand5  = wifiBand{attr: "band_5ghz", label: "5 GHz", suffix: "5G_H", bit: 2, mtu: "5g"}
	wifiBand6  = wifiBand{attr: "band_6ghz", label: "6 GHz", suffix: "6G", bit: 4, mtu: "6g"}
	// wifiBands are the bands a CR1000A or CR1000B shows, in the pages'
	// order. The keys with a bare 5G suffix are a second 5 GHz radio that
	// the interface shows only on a G3100; the CR1000B has none of them.
	wifiBands = []wifiBand{wifiBand24, wifiBand5, wifiBand6}
)

// wifiSecond5G is the suffix of the second 5 GHz radio's keys.
const wifiSecond5G = "5G"

func (b wifiBand) key(prefix string) string { return prefix + b.suffix }

// wifiKeyBand picks the band suffix out of a key: wl_ssid5G_H,
// Wireless_mode24G_he, enable_mac6G0 or mac_lst24G_0_7.
var wifiKeyBand = regexp.MustCompile(`(24G|5G_H|5G|6G)(0|_he|_turboqam|_0_\d+)?$`)

// wifiBits is the action_params of ui_wireless_singleradio for changes: the
// bit of each band whose keys they change, as the pages compute it from the
// bands whose fields changed. The second 5 GHz radio adds no bit: its
// changes count only on a G3100 (163@79800, wifi5g2Changed).
func wifiBits(changes []client.Change) int {
	bits := 0
	for _, ch := range changes {
		m := wifiKeyBand.FindStringSubmatch(ch.Key)
		if m == nil {
			continue
		}
		for _, b := range wifiBands {
			if m[1] == b.suffix {
				bits |= b.bit
			}
		}
	}
	return bits
}

// wifiAfter returns the pages as the router has them once changes are
// written, for the next request of a chain to compare with: a key changes on
// every page that has it, as the router keeps one value per key.
func wifiAfter(p pages, changes []client.Change) pages {
	out := pages{}
	for name, pg := range p {
		cfg := make(map[string]client.Cfg, len(pg.Cfg))
		for k, v := range pg.Cfg {
			cfg[k] = v
		}
		out[name] = &client.Page{Cfg: cfg, ROD: pg.ROD}
	}
	for _, ch := range changes {
		for _, pg := range out {
			if c, ok := pg.Cfg[ch.Key]; ok {
				c.Value = ch.Value
				pg.Cfg[ch.Key] = c
			}
		}
	}
	return out
}

// wifiFlag is a switch's stored value: "1" on, "0" off.
func wifiFlag(on bool) string {
	if on {
		return "1"
	}
	return "0"
}

// wifiSetIfPresent changes a key only if the page has it, as the
// interface's setCfg ignores a key its page doesn't define: the pages write
// the second 5 GHz radio's keys, which a CR1000B lacks.
func wifiSetIfPresent(c *changeSet, page, key, v string) {
	if c.p.has(page, key) {
		c.set(page, key, v)
	}
}

// wifiKnown reports whether a value is neither null nor unknown.
func wifiKnown(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

// wifiObject reads a nested object into m; a null or unknown object leaves
// m as it is, all null.
func wifiObject(o types.Object, m any) error {
	if !wifiKnown(o) {
		return nil
	}
	if diags := o.As(context.Background(), m, basetypes.ObjectAsOptions{}); diags.HasError() {
		return fmt.Errorf("reading the plan: %v", diags)
	}
	return nil
}

// wifiStrings reads a set or list of strings; ok is false when it isn't
// known.
func wifiStrings(v attr.Value) (out []string, ok bool, err error) {
	if !fullyKnown(v) || v.IsNull() {
		return nil, false, nil
	}
	var diags diag.Diagnostics
	switch t := v.(type) {
	case types.Set:
		diags = t.ElementsAs(context.Background(), &out, false)
	case types.List:
		diags = t.ElementsAs(context.Background(), &out, false)
	default:
		return nil, false, fmt.Errorf("%T isn't a collection", v)
	}
	if diags.HasError() {
		return nil, false, fmt.Errorf("reading the plan: %v", diags)
	}
	return out, true, nil
}

func wifiStringValues(s []string) []attr.Value {
	out := make([]attr.Value, len(s))
	for i, v := range s {
		out[i] = types.StringValue(v)
	}
	return out
}

// wifiMACUpper is a MAC address as MAC Authentication stores it: addDevice
// (app.js@100603) checks it with validMAC and stores it uppercase.
var wifiMACUpper = regexp.MustCompile(`^([0-9A-F]{2}:){5}[0-9A-F]{2}$`)

// wifiMACLower is a MAC address as Wi-Fi Traffic Prioritization stores it:
// taken verbatim from the known devices, which list them lowercase.
var wifiMACLower = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

// wifiPassphraseOK is the pages' passphrase check (M$, 9520@9802): 8 to 63
// printable ASCII characters.
func wifiPassphraseOK(s string) bool {
	if len(s) < 8 || len(s) > 63 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// wifiSlotList returns the slots of a list keyed <prefix><n>, n from 0 to
// count-1, that hold a value, in slot order, as getCfgRow reads them.
func wifiSlotList(p pages, page, prefix string, first, count int) []string {
	var out []string
	seen := map[string]bool{}
	for n := first; n < first+count; n++ {
		v := p.value(page, prefix+strconv.Itoa(n))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// wifiRepack orders a list's new entries as the interface leaves them after
// edits: the entries it already has in their order, then the added ones
// (sorted, as a set gives no order).
func wifiRepack(current, want []string) []string {
	wanted := map[string]bool{}
	for _, w := range want {
		wanted[w] = true
	}
	var out []string
	kept := map[string]bool{}
	for _, c := range current {
		if wanted[c] && !kept[c] {
			kept[c] = true
			out = append(out, c)
		}
	}
	var added []string
	for _, w := range want {
		if !kept[w] {
			kept[w] = true
			added = append(added, w)
		}
	}
	sort.Strings(added)
	return append(out, added...)
}

// wifiModeFlags are the pages' mode tables (163@66984, 2925@78040): the
// companions Wireless_mode<band>_he and Wireless_mode<band>_turboqam that
// each 802.11 mode is written with.
var wifiModeFlags = map[string]map[string][2]string{
	wifiBand24.suffix: {"bgnhe": {"1", "1"}, "bgn": {"0", "0"}, "n": {"0", "0"}, "he": {"1", "0"}},
	wifiBand5.suffix:  {"anvhe": {"1", "1"}, "anv": {"0", "1"}, "v": {"0", "1"}, "he": {"1", "0"}},
}

// wifiSetMode changes a band's 802.11 mode, with its companions, as the
// pages write it. A mode the band's table lacks fails, as the pages throw
// on one.
func wifiSetMode(c *changeSet, page string, b wifiBand, mode string) error {
	flags, ok := wifiModeFlags[b.suffix][mode]
	if !ok {
		return fmt.Errorf("the pages have no %s mode %q", b.label, mode)
	}
	c.set(page, b.key("Wireless_mode"), mode)
	c.set(page, b.key("Wireless_mode")+"_he", flags[0])
	c.set(page, b.key("Wireless_mode")+"_turboqam", flags[1])
	return nil
}

// wifiPending is a key's value once c is written: the change c holds for
// it, or else the router's.
func wifiPending(c *changeSet, page, key string) string {
	for _, ch := range c.out {
		if ch.Key == key {
			return ch.Value
		}
	}
	return c.p.value(page, key)
}

// wifiPlanChecked is a singleton whose plans check adds diagnostics to: the
// singleton's modifyPlan can't report an error.
type wifiPlanChecked[M any] struct {
	*singleton[M]
	check func(plan *M, diags *diag.Diagnostics)
}

func (r *wifiPlanChecked[M]) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	r.singleton.ModifyPlan(ctx, req, resp)
	if req.Plan.Raw.IsNull() || resp.Diagnostics.HasError() {
		return
	}
	var plan M
	resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.check(&plan, &resp.Diagnostics)
}
