// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Radio Management (Wi-Fi > Radio Management, chunk 2925 in its parent
// 7284) edits cgi_wifi_channel_settings.js's Wireless_enable<S> (the radio's
// switch), wireless_channel<S>, the width (wifiWidthPrefix<S>) and
// Wireless_mode<S> with its companions Wireless_mode<S>_he and
// Wireless_mode<S>_turboqam, per band <S> of 24G, 5G_H and 6G, and saves them
// (sendData, 2925@77991) with action ui_wireless_single when a channel or
// width changes, a radio turns on or a mode changes, else with
// ui_wireless_singleradio and action_params the changed bands' bits. Its
// Scan Settings modal (app.js@111938) edits cgi_wifi_channel.js's
// channel_keep<S> (one checkbox for every band) and wireless_dfs_H and
// wireless_dfs (one checkbox), and saves them with ui_wireless_single. Each
// waits for the router's answer, as the pages do.
//
// Network Connections' Wi-Fi access point settings (chunk 7716) edit
// cgi_net_connections.js's <p>_mtu_enable and <p>_mtu per band <p> of 24g, 5g
// and 6g, each band's page saving its own with ui_mtu_settings and waiting
// 3 s (SaveSettings, 7716@10098).
//
// Scan (ui_wireless_newscan) is an action, not a setting, and isn't offered.
const (
	// wifiWidthPrefix is the width keys' prefix, as the router spells it.
	wifiWidthPrefix = "wireless_bandwith" //nolint:misspell // the router's key

	wifiChannelSettingsPage = "wifi_channel_settings"
	wifiChannelPage         = "wifi_channel"
	wifiNetConnectionsPage  = "net_connections"
)

// wifiWidths5 are the 5 and 6 GHz widths, as the Width select writes new
// ones: the index of each in its table T, ["20","40","80","40","80","160"]
// (2925@28328).
var wifiWidths5 = map[string]string{"20": "0", "40": "1", "80": "2", "160": "5"}

// wifiReadWidths5 reads every index of T, "3" and "4" as the select labels
// them.
var wifiReadWidths5 = map[string]string{"0": "20", "1": "40", "2": "80", "3": "40", "4": "80", "5": "160"}

// wifiMTUModes is the MTU select (7716@9119).
var wifiMTUModes = map[string]string{"auto": "0", "dhcp": "2", "manual": "1"}

// A wifiRadioSpec is what Radio Management offers on one band.
type wifiRadioSpec struct {
	band      wifiBand
	channels  []string          // the Channel select's options, "auto" first
	widths    map[string]string // width -> the value new options write
	readWidth map[string]string // stored value -> width
	// allowed are the widths the Width select offers on a channel; the
	// first is the one choosing the channel resets the width to, which on
	// 2.4 GHz only Auto does.
	allowed func(channel string) []string
	modes   map[string]string // the 802.11 Mode select: name -> stored
}

func wifiChannelRange(first, last, step int) []string {
	out := []string{"auto"}
	for c := first; c <= last; c += step {
		out = append(out, strconv.Itoa(c))
	}
	return out
}

var wifiRadioSpecs = []wifiRadioSpec{
	{
		band:      wifiBand24,
		channels:  wifiChannelRange(1, 11, 1), // 2925@37701
		widths:    map[string]string{"20": "0", "40": "1", "20/40": "2"},
		readWidth: map[string]string{"0": "20", "1": "40", "2": "20/40"},
		// Auto sets 20/40 MHz and disables the select (2925@63809).
		allowed: func(channel string) []string {
			if channel == "auto" {
				return []string{"20/40"}
			}
			return []string{"20/40", "20", "40"}
		},
		modes: map[string]string{"compatibility": "bgnhe", "legacy": "bgn"},
	},
	{
		band:      wifiBand5,
		channels:  []string{"auto", "36", "40", "44", "48", "149", "153", "157", "161", "165"}, // 2925@48181
		widths:    wifiWidths5,
		readWidth: wifiReadWidths5,
		// S (2925@27774), and the reset to 20 MHz on 165, else 80 MHz
		// (2925@65092).
		allowed: func(channel string) []string {
			switch {
			case channel == "auto":
				return []string{"80"}
			case channel == "165":
				return []string{"20"}
			case slices.Contains([]string{"36", "40", "44", "48"}, channel):
				return []string{"80", "20", "40", "160"}
			}
			return []string{"80", "20", "40"}
		},
		modes: map[string]string{"compatibility": "anvhe", "legacy": "anv"},
	},
	{
		band:      wifiBand6,
		channels:  wifiChannelRange(33, 229, 4), // 2925@60630
		widths:    wifiWidths5,
		readWidth: wifiReadWidths5,
		// wifi6gBands (2925@61185), and the reset to 40 MHz on 225 and 229,
		// else 160 MHz (2925@65306); Auto disables the select.
		allowed: func(channel string) []string {
			switch channel {
			case "auto":
				return []string{"160"}
			case "225", "229":
				return []string{"40", "20"}
			}
			return []string{"160", "20", "40", "80"}
		},
		modes: map[string]string{"compatibility": "he"},
	},
}

var wifiRadioBandAttrTypes = map[string]attr.Type{
	"enabled":  types.BoolType,
	"channel":  types.StringType,
	"width":    types.StringType,
	"mode":     types.StringType,
	"mtu_mode": types.StringType,
	"mtu":      types.Int64Type,
}

type wifiRadioModel struct {
	ID          types.String `tfsdk:"id"`
	Band24      types.Object `tfsdk:"band_24ghz"`
	Band5       types.Object `tfsdk:"band_5ghz"`
	Band6       types.Object `tfsdk:"band_6ghz"`
	KeepChannel types.Bool   `tfsdk:"keep_channel"`
	DFSChannels types.Bool   `tfsdk:"dfs_channels"`
}

func (m *wifiRadioModel) band(b wifiBand) *types.Object {
	switch b {
	case wifiBand24:
		return &m.Band24
	case wifiBand5:
		return &m.Band5
	default:
		return &m.Band6
	}
}

type wifiRadioBandModel struct {
	Enabled types.Bool   `tfsdk:"enabled"`
	Channel types.String `tfsdk:"channel"`
	Width   types.String `tfsdk:"width"`
	Mode    types.String `tfsdk:"mode"`
	MTUMode types.String `tfsdk:"mtu_mode"`
	MTU     types.Int64  `tfsdk:"mtu"`
}

// wifiKeepKeys and wifiDFSKeys are the Scan Settings checkboxes' keys.
var (
	wifiKeepKeys = []string{"channel_keep24G", "channel_keep5G_H", "channel_keep5G", "channel_keep6G"}
	wifiDFSKeys  = []string{"wireless_dfs_H", "wireless_dfs"}
)

// wifiAnyOn reads a checkbox that sets several keys: checked when any is
// "1", as the modal shows it; null when the page has none.
func wifiAnyOn(p pages, page string, keys []string) types.Bool {
	found, on := false, false
	for _, k := range keys {
		if p.has(page, k) {
			found = true
			on = on || p.value(page, k) == "1"
		}
	}
	if !found {
		return types.BoolNull()
	}
	return types.BoolValue(on)
}

func (s wifiRadioSpec) readChannel(stored string) string {
	if stored == "0" {
		return "auto"
	}
	return stored
}

func (s wifiRadioSpec) storedChannel(channel string) string {
	if channel == "auto" {
		return "0"
	}
	return channel
}

func (s wifiRadioSpec) width(stored string) string {
	if w, ok := s.readWidth[stored]; ok {
		return w
	}
	return stored
}

func wifiReadRadioBand(p pages, s wifiRadioSpec) (types.Object, error) {
	const pg = wifiChannelSettingsPage
	b := s.band
	if !p.has(pg, b.key("Wireless_enable")) {
		return types.ObjectNull(wifiRadioBandAttrTypes), nil
	}
	channel, width := types.StringNull(), types.StringNull()
	if p.has(pg, b.key("wireless_channel")) {
		channel = types.StringValue(s.readChannel(p.value(pg, b.key("wireless_channel"))))
	}
	if p.has(pg, b.key(wifiWidthPrefix)) {
		width = types.StringValue(s.width(p.value(pg, b.key(wifiWidthPrefix))))
	}
	mtu, err := p.int64Value(wifiNetConnectionsPage, b.mtu+"_mtu")
	if err != nil {
		return types.Object{}, err
	}
	obj, diags := types.ObjectValue(wifiRadioBandAttrTypes, map[string]attr.Value{
		"enabled":  p.flagValue(pg, b.key("Wireless_enable")),
		"channel":  channel,
		"width":    width,
		"mode":     p.enumValue(pg, b.key("Wireless_mode"), s.modes),
		"mtu_mode": p.enumValue(wifiNetConnectionsPage, b.mtu+"_mtu_enable", wifiMTUModes),
		"mtu":      mtu,
	})
	if diags.HasError() {
		return types.Object{}, fmt.Errorf("reading the %s radio: %v", b.label, diags)
	}
	return obj, nil
}

func wifiRadioBandSchema(s wifiRadioSpec) schema.SingleNestedAttribute {
	b := s.band
	k := func(prefix string) string { return "`" + b.key(prefix) + "`" }
	widths := enumNames(s.widths)
	var channelNote, widthNote, modeNote string
	switch b {
	case wifiBand24:
		channelNote = "`auto` or 1 to 11"
		widthNote = "`20`, `40` or `20/40` MHz; `20/40` with channel `auto`"
		modeNote = "`compatibility` (802.11b/g/n/ax, `bgnhe`) or `legacy` (802.11b/g/n, `bgn`)"
	case wifiBand5:
		channelNote = "`auto`, 36, 40, 44, 48, 149, 153, 157, 161 or 165"
		widthNote = "20, 40, 80 or 160 MHz: 80 with channel `auto`, 20 on 165, up to 80 on 149 to 161, up to 160 on 36 to 48. " +
			"The router's `3` and `4` read as 40 and 80, as the page labels them"
		modeNote = "`compatibility` (802.11a/n/ac/ax, `anvhe`) or `legacy` (802.11a/n/ac, `anv`)"
	default:
		channelNote = "`auto`, or 33 to 229 in steps of 4"
		widthNote = "20, 40, 80 or 160 MHz: 160 with channel `auto`, up to 40 on 225 and 229. The router's `3` and `4` read " +
			"as 40 and 80, as the page labels them"
		modeNote = "only `compatibility` (802.11ax, `he`), which the page shows and never writes"
	}
	return schema.SingleNestedAttribute{
		MarkdownDescription: "The " + b.label + " radio. Unset attributes are left as the router has them.",
		Optional:            true,
		Computed:            true,
		PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
		Attributes: map[string]schema.Attribute{
			"enabled": storedBool("Whether the radio is on (" + k("Wireless_enable") + "). Turning the 6 GHz radio on with SON " +
				"and the 6 GHz network on sets the 2.4 and 5 GHz networks' security to `wpa2wpa3` unless it is `wpa3`, and " +
				"turns the IoT network on (`iot_enable`), as the page does; turning it off where they are `wpa2wpa3` is refused, " +
				"as the page would leave them with the router's backup security, which the CR1000B doesn't keep."),
			"channel": storedString("The channel ("+k("wireless_channel")+"): "+channelNote+". It can be changed only while the "+
				"radio is on.", stringvalidator.OneOf(s.channels...)),
			"width": storedString("The channel width in MHz ("+k(wifiWidthPrefix)+"): "+widthNote+". It can be changed "+
				"only while the radio is on. Changing a 5 or 6 GHz channel, or choosing `auto`, with the width unset sets "+
				"the width the page resets it to.",
				stringvalidator.OneOf(widths...)),
			"mode": storedString("The 802.11 mode ("+k("Wireless_mode")+", with its companions): "+modeNote+". With SON, the "+
				"6 GHz network and the 6 GHz radio on, the 2.4 and 5 GHz modes are `compatibility` and can't be changed.",
				stringvalidator.OneOf(enumNames(s.modes)...)),
			"mtu_mode": storedString("How the access point's MTU is set (`"+b.mtu+"_mtu_enable`), as Network Connections' "+
				"settings for it set it: "+quoted(enumNames(wifiMTUModes))+".", stringvalidator.OneOf(enumNames(wifiMTUModes)...)),
			"mtu": storedInt64("The access point's MTU (`"+b.mtu+"_mtu`), 68 to 1500, which the page writes only with "+
				"`mtu_mode` `manual`.", int64validator.Between(68, 1500)),
		},
	}
}

// NewWifiRadioResource returns `cr1000_wifi_radio`.
func NewWifiRadioResource() resource.Resource {
	attrs := map[string]schema.Attribute{
		"id": idAttribute(),
		"keep_channel": storedBool("Whether the chosen channels survive a power cycle (`channel_keep24G`, " +
			"`channel_keep5G_H`, `channel_keep6G`, all set alike; `true` when any is on, as Scan Settings shows it)."),
		"dfs_channels": storedBool("Whether a channel scan may choose DFS channels (`wireless_dfs_H`, and `wireless_dfs` " +
			"where the router has it)."),
	}
	for _, s := range wifiRadioSpecs {
		attrs[s.band.attr] = wifiRadioBandSchema(s)
	}
	return &singleton[wifiRadioModel]{
		name:  "wifi_radio",
		what:  "the Wi-Fi radios",
		pages: []string{wifiChannelSettingsPage, wifiChannelPage, wifiNetConnectionsPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's Wi-Fi radios, as Wi-Fi > Radio Management and its Scan Settings set them, with " +
				"each access point's MTU from Network Settings > Network Connections. The networks are `cr1000_wifi`'s. The " +
				"router has one set: creating this resource adopts their settings, and destroying it changes nothing.",
			Attributes: attrs,
		},
		read: func(p pages, prior *wifiRadioModel) (*wifiRadioModel, error) {
			m := &wifiRadioModel{
				ID:          keepID(prior.ID),
				KeepChannel: wifiAnyOn(p, wifiChannelPage, wifiKeepKeys),
				DFSChannels: wifiAnyOn(p, wifiChannelPage, wifiDFSKeys),
			}
			for _, s := range wifiRadioSpecs {
				obj, err := wifiReadRadioBand(p, s)
				if err != nil {
					return nil, err
				}
				*m.band(s.band) = obj
			}
			return m, nil
		},
		writes: wifiRadioWrites,
	}
}

func wifiRadioWrites(p pages, plan, _, _ *wifiRadioModel) ([]client.Write, error) {
	bands := make([]wifiRadioBandModel, len(wifiRadioSpecs))
	for i, s := range wifiRadioSpecs {
		if err := wifiObject(*plan.band(s.band), &bands[i]); err != nil {
			return nil, err
		}
	}
	var out []client.Write
	w, err := wifiRadioSave(p, bands)
	if err != nil {
		return nil, err
	}
	if w != nil {
		out = append(out, *w)
	}
	if w := wifiScanSettings(p, plan); w != nil {
		out = append(out, *w)
	}
	for i, s := range wifiRadioSpecs {
		w, err := wifiMTUWrite(p, s.band, bands[i])
		if err != nil {
			return nil, err
		}
		if w != nil {
			out = append(out, *w)
		}
	}
	return out, nil
}

// wifiRadioSave is Radio Management's Apply Changes request, as sendData
// (2925@77991) sends it; nil when it changes nothing.
func wifiRadioSave(p pages, bands []wifiRadioBandModel) (*client.Write, error) {
	const pg = wifiChannelSettingsPage
	get := func(k string) string { return p.value(pg, k) }
	c := newChanges(p)
	restart := false
	for i, s := range wifiRadioSpecs {
		b, m := s.band, bands[i]
		if !p.has(pg, b.key("Wireless_enable")) {
			continue
		}
		c.flag(pg, b.key("Wireless_enable"), m.Enabled)
		radioOn := wifiPending(c, pg, b.key("Wireless_enable")) == "1"
		if radioOn && get(b.key("Wireless_enable")) != "1" {
			restart = true
		}
		chKey, wKey := b.key("wireless_channel"), b.key(wifiWidthPrefix)
		channel := s.readChannel(get(chKey))
		if wifiKnown(m.Channel) {
			channel = m.Channel.ValueString()
		}
		channelChanged := s.storedChannel(channel) != get(chKey)
		if channelChanged {
			c.set(pg, chKey, s.storedChannel(channel))
		}
		switch {
		case wifiKnown(m.Width) && (channelChanged || s.width(get(wKey)) != m.Width.ValueString()):
			if !slices.Contains(s.allowed(channel), m.Width.ValueString()) {
				return nil, fmt.Errorf("%s: the page offers %s MHz on channel %s", b.attr, quoted(s.allowed(channel)), channel)
			}
			c.set(pg, wKey, s.widths[m.Width.ValueString()])
		case channelChanged && (b != wifiBand24 || channel == "auto"):
			// Choosing a 5 or 6 GHz channel resets the width (2925@65092),
			// and so does choosing Auto on 2.4 GHz (2925@63809).
			c.set(pg, wKey, s.widths[s.allowed(channel)[0]])
		}
		if c.changed(chKey, wKey) {
			if !radioOn {
				return nil, fmt.Errorf("%s: the page changes the channel and width only while the radio is on", b.attr)
			}
			restart = true
		}
		if wifiKnown(m.Mode) && p.enumValue(pg, b.key("Wireless_mode"), s.modes).ValueString() != m.Mode.ValueString() {
			if b == wifiBand6 {
				return nil, fmt.Errorf("the router's 6 GHz mode is %q, and the page never writes it", get(b.key("Wireless_mode")))
			}
			if err := wifiSetMode(c, pg, b, s.modes[m.Mode.ValueString()]); err != nil {
				return nil, err
			}
			restart = true
		}
	}

	// With SON and the 6 GHz network on, the 6 GHz radio's switch decides
	// whether the 6 GHz network serves every device (wifi6gAllDevices,
	// 2925@61638), which disables the 2.4 and 5 GHz mode selects.
	sixOn := wifiPending(c, pg, "Wireless_enable6G") == "1"
	allDevices := get("mesh_enable") == "1" && sixOn && get("wl_enable6G") == "1"
	sixChanges := p.has(pg, "Wireless_enable6G") && wifiPending(c, pg, "Wireless_enable6G") != get("Wireless_enable6G")
	extra := 0
	for i, s := range wifiRadioSpecs[:2] {
		b, m := s.band, bands[i]
		key := b.key("Wireless_mode")
		if !allDevices || !p.has(pg, key) {
			continue
		}
		if wifiKnown(m.Mode) && m.Mode.ValueString() != "compatibility" && (sixChanges || wifiPending(c, pg, key) != get(key)) {
			return nil, fmt.Errorf("%s.mode: with SON, the 6 GHz network and the 6 GHz radio on, the page keeps the 2.4 and "+
				"5 GHz modes at compatibility", b.attr)
		}
		if wifiPending(c, pg, key) != get(key) && !sixChanges {
			return nil, fmt.Errorf("%s.mode: with SON, the 6 GHz network and the 6 GHz radio on, the page doesn't change "+
				"the 2.4 and 5 GHz modes", b.attr)
		}
	}
	if sixChanges {
		if allDevices {
			for _, b := range []wifiBand{wifiBand24, wifiBand5} {
				if key := b.key("security_type"); p.has(pg, key) && get(key) != "wpa3" {
					c.set(pg, key, "wpa2wpa3")
				}
			}
			for i, b := range []wifiBand{wifiBand24, wifiBand5} {
				mode := wifiRadioSpecs[i].modes["compatibility"]
				if p.has(pg, b.key("Wireless_mode")) && wifiPending(c, pg, b.key("Wireless_mode")) != mode {
					if err := wifiSetMode(c, pg, b, mode); err != nil {
						return nil, err
					}
					restart = true
				}
			}
			c.set(pg, "iot_enable", "1")
			extra |= wifiBand24.bit
		} else {
			for _, b := range []wifiBand{wifiBand24, wifiBand5} {
				if get(b.key("security_type")) != "wpa2wpa3" {
					continue
				}
				// The page writes wifi_security_type_backup_<band> in place
				// of wpa2wpa3, an empty security where the router has no
				// such key, as the CR1000B hasn't.
				backup := "wifi_security_type_backup_" + b.suffix
				if p.value(pg, backup) == "" {
					return nil, fmt.Errorf("the %s network's security is wpa2wpa3, which serves only while SON, the 6 GHz "+
						"network and the 6 GHz radio are on, and the page would replace it with a backup security this "+
						"router doesn't keep: first set `cr1000_wifi`'s 2.4 and 5 GHz security to wpa3, or turn its 6 GHz network "+
						"off with another security", b.label)
				}
				c.set(pg, b.key("security_type"), p.value(pg, backup))
			}
		}
	}
	if c.empty() {
		return nil, nil
	}
	changes := c.list()
	if restart {
		return &client.Write{Action: "ui_wireless_single", Changes: changes}, nil
	}
	return &client.Write{Action: "ui_wireless_singleradio", Params: strconv.Itoa(wifiBits(changes) | extra), Changes: changes}, nil
}

// wifiScanSettings is the Scan Settings modal's request (app.js@113066);
// nil when it changes nothing. A checkbox is written only when it reads
// otherwise, and then to every key it sets.
func wifiScanSettings(p pages, plan *wifiRadioModel) *client.Write {
	const pg = wifiChannelPage
	c := newChanges(p)
	for _, f := range []struct {
		v    types.Bool
		keys []string
	}{{plan.KeepChannel, wifiKeepKeys}, {plan.DFSChannels, wifiDFSKeys}} {
		if !wifiKnown(f.v) || wifiAnyOn(p, pg, f.keys).Equal(f.v) {
			continue
		}
		for _, k := range f.keys {
			wifiSetIfPresent(c, pg, k, wifiFlag(f.v.ValueBool()))
		}
	}
	if c.empty() {
		return nil
	}
	return &client.Write{Action: "ui_wireless_single", Changes: c.list()}
}

// wifiMTUWrite is one access point's settings page's request
// (SaveSettings, 7716@10098); nil when it changes nothing.
func wifiMTUWrite(p pages, b wifiBand, m wifiRadioBandModel) (*client.Write, error) {
	const pg = wifiNetConnectionsPage
	modeKey, mtuKey := b.mtu+"_mtu_enable", b.mtu+"_mtu"
	c := newChanges(p)
	c.enum(pg, modeKey, m.MTUMode, wifiMTUModes)
	manual := wifiPending(c, pg, modeKey) == wifiMTUModes["manual"]
	if wifiKnown(m.MTU) {
		if manual {
			c.int64(pg, mtuKey, m.MTU)
		} else if p.value(pg, mtuKey) != strconv.FormatInt(m.MTU.ValueInt64(), 10) {
			return nil, errors.New(b.attr + ".mtu: the page writes the MTU only with mtu_mode manual")
		}
	}
	if c.empty() {
		return nil, nil
	}
	return &client.Write{Action: "ui_mtu_settings", Changes: c.list(), Wait: 3 * time.Second}, nil
}
