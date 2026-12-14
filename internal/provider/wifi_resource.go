// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Primary Network page (Wi-Fi > Primary Network, chunk 163) edits
// cgi_wifi_primary.js's mesh_enable (SON) and, per band <S> of 24G, 5G_H and
// 6G: wl_enable<S> (the network's switch; the radio's is Radio Management's),
// wl_ssid<S>, sharedkey<S>, broadcast_enable<S> ("0" broadcasts),
// security_type<S>, groupkey_enable<S>, groupkey_time<S>, qos_enable<S> and
// qos_powersave<S>; and its MAC Authentication modal (app.js@97603) edits
// enable_mac<S>0, wl_macmode<S>0 and mac_lst<S>_0_0 to _31.
//
// One apply sends the page's requests in the order a person would:
//
//  1. The SON switch, which applies at once (sonChange, 163@51784):
//     mesh_enable, and the copies and security it writes with it, with
//     action ui_wireless_single, or, when only mesh_enable turns off,
//     ui_wireless_singleradio with action_params 3 (ui_son_disable without
//     6 GHz).
//  2. Apply Changes (sendData, 163@66955): the changed keys, with action
//     ui_wireless_singleradio and action_params the bits of the bands they
//     belong to (1 2.4 GHz, 2 5 GHz, 4 6 GHz), or ui_wireless_single when
//     the 6 GHz network's switch forces a mode.
//  3. The MAC Authentication modal's Apply (updateMacFilter, app.js@103586),
//     with ui_wireless_singleradio: once for every band with SON on (the
//     "master" list, action_params 7), else once per band changed.
//
// Each waits for the router's answer, as the page does (wait 0).
//
// With SON on, the page writes one name, passphrase, broadcast switch, MAC
// Authentication list and (2.4 and 5 GHz) security to every band. This
// resource keeps the router's per-band keys as per-band attributes, and with
// SON on refuses a plan whose bands differ in those, so that it can express
// nothing the page wouldn't write; the passphrases, which never reach a
// plan, are written to every band with SON on.
const wifiPrimaryPage = "wifi_primary"

// wifiMACSlots is how many addresses a MAC Authentication list holds.
const wifiMACSlots = 32

// wifiSecurity is the Security select's options (wifiSecurityOptions,
// 163@81534): wpa3 and wpa2wpa3 while the 6 GHz network serves every device
// (SON, the 6 GHz network and the 6 GHz radio on), else wpa3, wpa2 and open.
var wifiSecurity = map[string]string{"wpa3": "wpa3", "wpa2wpa3": "wpa2wpa3", "wpa2": "wpa2", "open": "open"}

// wifiSecurity6G is the 6 GHz Security select's one option (163@33480). The
// page never writes security_type6G.
var wifiSecurity6G = map[string]string{"wpa3": "wpa3"}

// wifiMACMode is the Device Access switch (customOn "allow", customOff
// "deny").
var wifiMACMode = map[string]string{"allow": "allow", "deny": "deny"}

var wifiMACAttrTypes = map[string]attr.Type{
	"enabled":   types.BoolType,
	"mode":      types.StringType,
	"addresses": types.SetType{ElemType: types.StringType},
}

var wifiBandAttrTypes = map[string]attr.Type{
	"enabled":            types.BoolType,
	"ssid":               types.StringType,
	"security":           types.StringType,
	"broadcast":          types.BoolType,
	"group_key_enabled":  types.BoolType,
	"group_key_interval": types.Int64Type,
	"wmm":                types.BoolType,
	"wmm_power_save":     types.BoolType,
	"mac_authentication": types.ObjectType{AttrTypes: wifiMACAttrTypes},
}

type wifiModel struct {
	ID                    types.String `tfsdk:"id"`
	SONEnabled            types.Bool   `tfsdk:"son_enabled"`
	Band24                types.Object `tfsdk:"band_24ghz"`
	Band5                 types.Object `tfsdk:"band_5ghz"`
	Band6                 types.Object `tfsdk:"band_6ghz"`
	Passphrase24WO        types.String `tfsdk:"passphrase_24ghz_wo"`
	Passphrase24WOVersion types.Int64  `tfsdk:"passphrase_24ghz_wo_version"`
	Passphrase5WO         types.String `tfsdk:"passphrase_5ghz_wo"`
	Passphrase5WOVersion  types.Int64  `tfsdk:"passphrase_5ghz_wo_version"`
	Passphrase6WO         types.String `tfsdk:"passphrase_6ghz_wo"`
	Passphrase6WOVersion  types.Int64  `tfsdk:"passphrase_6ghz_wo_version"`
}

func (m *wifiModel) band(b wifiBand) *types.Object {
	switch b {
	case wifiBand24:
		return &m.Band24
	case wifiBand5:
		return &m.Band5
	default:
		return &m.Band6
	}
}

func (m *wifiModel) passphrase(b wifiBand) (wo types.String, version *types.Int64) {
	switch b {
	case wifiBand24:
		return m.Passphrase24WO, &m.Passphrase24WOVersion
	case wifiBand5:
		return m.Passphrase5WO, &m.Passphrase5WOVersion
	default:
		return m.Passphrase6WO, &m.Passphrase6WOVersion
	}
}

type wifiBandModel struct {
	Enabled           types.Bool   `tfsdk:"enabled"`
	SSID              types.String `tfsdk:"ssid"`
	Security          types.String `tfsdk:"security"`
	Broadcast         types.Bool   `tfsdk:"broadcast"`
	GroupKeyEnabled   types.Bool   `tfsdk:"group_key_enabled"`
	GroupKeyInterval  types.Int64  `tfsdk:"group_key_interval"`
	WMM               types.Bool   `tfsdk:"wmm"`
	WMMPowerSave      types.Bool   `tfsdk:"wmm_power_save"`
	MACAuthentication types.Object `tfsdk:"mac_authentication"`
}

type wifiMACModel struct {
	Enabled   types.Bool   `tfsdk:"enabled"`
	Mode      types.String `tfsdk:"mode"`
	Addresses types.Set    `tfsdk:"addresses"`
}

// wifiPlanBand is one band of a plan or configuration, null where it holds
// nothing.
type wifiPlanBand struct {
	band           wifiBand
	m              wifiBandModel
	mac            wifiMACModel
	addresses      []string
	addressesKnown bool
	passphrase     string
	passphraseDue  bool
}

func wifiPlanBands(m *wifiModel) ([]*wifiPlanBand, error) {
	var out []*wifiPlanBand
	for _, b := range wifiBands {
		pb := &wifiPlanBand{band: b}
		if err := wifiObject(*m.band(b), &pb.m); err != nil {
			return nil, err
		}
		if err := wifiObject(pb.m.MACAuthentication, &pb.mac); err != nil {
			return nil, err
		}
		addresses, ok, err := wifiStrings(pb.mac.Addresses)
		if err != nil {
			return nil, err
		}
		sort.Strings(addresses)
		pb.addresses, pb.addressesKnown = addresses, ok
		out = append(out, pb)
	}
	return out, nil
}

// wifiSplits lists what bands hold that SON on wouldn't write: with SON
// on, the page has one name, broadcast switch, MAC Authentication list and
// 2.4 and 5 GHz security (the 6 GHz one is always wpa3) for every band.
// Values not known are left out.
func wifiSplits(bands []*wifiPlanBand) []string {
	var out []string
	same := func(what string, which []*wifiPlanBand, get func(*wifiPlanBand) (string, bool)) {
		var first *wifiPlanBand
		var want string
		for _, pb := range which {
			v, ok := get(pb)
			if !ok {
				continue
			}
			if first == nil {
				first, want = pb, v
				continue
			}
			if v != want {
				out = append(out, fmt.Sprintf("%s.%s is %s where %s.%s is %s", pb.band.attr, what, v, first.band.attr, what, want))
			}
		}
	}
	value := func(f func(*wifiPlanBand) attr.Value) func(*wifiPlanBand) (string, bool) {
		return func(pb *wifiPlanBand) (string, bool) {
			v := f(pb)
			if !wifiKnown(v) {
				return "", false
			}
			return v.String(), true
		}
	}
	same("ssid", bands, value(func(pb *wifiPlanBand) attr.Value { return pb.m.SSID }))
	same("broadcast", bands, value(func(pb *wifiPlanBand) attr.Value { return pb.m.Broadcast }))
	same("security", bands[:2], value(func(pb *wifiPlanBand) attr.Value { return pb.m.Security }))
	same("mac_authentication.enabled", bands, value(func(pb *wifiPlanBand) attr.Value { return pb.mac.Enabled }))
	same("mac_authentication.mode", bands, value(func(pb *wifiPlanBand) attr.Value { return pb.mac.Mode }))
	same("mac_authentication.addresses", bands, func(pb *wifiPlanBand) (string, bool) {
		return "[" + strings.Join(pb.addresses, ", ") + "]", pb.addressesKnown
	})
	return out
}

// wifiSplitReason says why SON refuses a split.
const wifiSplitReason = ": the Primary Network page writes one name, broadcast switch, MAC Authentication list and 2.4 " +
	"and 5 GHz security to every band"

// wifiSplitErrors reports each split of bands, for SON on.
func wifiSplitErrors(bands []*wifiPlanBand, diags *diag.Diagnostics) {
	for _, s := range wifiSplits(bands) {
		diags.AddError("SON writes one network to every band", "With SON on, "+s+wifiSplitReason+". Set them alike.")
	}
}

// wifiSharedPassphrase checks that the passphrases bands are given agree,
// as SON on writes one to every band, and gives it to every band.
func wifiSharedPassphrase(bands []*wifiPlanBand) error {
	var first *wifiPlanBand
	for _, pb := range bands {
		if !pb.passphraseDue {
			continue
		}
		if first == nil {
			first = pb
			continue
		}
		if pb.passphrase != first.passphrase {
			return fmt.Errorf("with SON on, the page writes one passphrase to every band, and passphrase_%s_wo differs from passphrase_%s_wo",
				strings.TrimPrefix(pb.band.attr, "band_"), strings.TrimPrefix(first.band.attr, "band_"))
		}
	}
	if first != nil {
		for _, pb := range bands {
			pb.passphrase, pb.passphraseDue = first.passphrase, true
		}
	}
	return nil
}

func wifiDecodeWMM(v string) bool       { return v == "on" || v == "1" } // 163@47977
func wifiDecodePowerSave(v string) bool { return v == "on" }

// wifiDecodedBool reads a switch a decoder reads; null when the page hasn't
// it.
func wifiDecodedBool(p pages, page, key string, decode func(string) bool) types.Bool {
	if !p.has(page, key) {
		return types.BoolNull()
	}
	return types.BoolValue(decode(p.value(page, key)))
}

// wifiSetDecoded changes a switch a decoder reads, unless it already reads
// as v: the page reads a stored "on" as WMM on, so a stored "on" isn't
// rewritten as "1".
func wifiSetDecoded(c *changeSet, page, key string, v types.Bool, decode func(string) bool, on, off string) {
	if !wifiKnown(v) || (c.p.has(page, key) && decode(c.p.value(page, key)) == v.ValueBool()) {
		return
	}
	if v.ValueBool() {
		c.set(page, key, on)
	} else {
		c.set(page, key, off)
	}
}

func wifiReadMAC(p pages, bandSuffix string) (types.Object, error) {
	const pg = wifiPrimaryPage
	if !p.has(pg, "enable_mac"+bandSuffix+"0") {
		return types.ObjectNull(wifiMACAttrTypes), nil
	}
	addresses := wifiSlotList(p, pg, "mac_lst"+bandSuffix+"_0_", 0, wifiMACSlots)
	set, diags := types.SetValue(types.StringType, wifiStringValues(addresses))
	if diags.HasError() {
		return types.Object{}, fmt.Errorf("reading the %s MAC Authentication list: %v", bandSuffix, diags)
	}
	obj, diags := types.ObjectValue(wifiMACAttrTypes, map[string]attr.Value{
		"enabled":   p.flagValue(pg, "enable_mac"+bandSuffix+"0"),
		"mode":      p.enumValue(pg, "wl_macmode"+bandSuffix+"0", wifiMACMode),
		"addresses": set,
	})
	if diags.HasError() {
		return types.Object{}, fmt.Errorf("reading the %s MAC Authentication list: %v", bandSuffix, diags)
	}
	return obj, nil
}

func wifiReadBand(p pages, b wifiBand) (types.Object, error) {
	const pg = wifiPrimaryPage
	if !p.has(pg, b.key("wl_enable")) {
		return types.ObjectNull(wifiBandAttrTypes), nil
	}
	interval, err := p.int64Value(pg, b.key("groupkey_time"))
	if err != nil {
		return types.Object{}, err
	}
	mac, err := wifiReadMAC(p, b.suffix)
	if err != nil {
		return types.Object{}, err
	}
	security := wifiSecurity
	if b == wifiBand6 {
		security = wifiSecurity6G
	}
	obj, diags := types.ObjectValue(wifiBandAttrTypes, map[string]attr.Value{
		"enabled":            p.flagValue(pg, b.key("wl_enable")),
		"ssid":               p.stringValue(pg, b.key("wl_ssid")),
		"security":           p.enumValue(pg, b.key("security_type"), security),
		"broadcast":          p.invertedValue(pg, b.key("broadcast_enable")),
		"group_key_enabled":  p.flagValue(pg, b.key("groupkey_enable")),
		"group_key_interval": interval,
		"wmm":                wifiDecodedBool(p, pg, b.key("qos_enable"), wifiDecodeWMM),
		"wmm_power_save":     wifiDecodedBool(p, pg, b.key("qos_powersave"), wifiDecodePowerSave),
		"mac_authentication": mac,
	})
	if diags.HasError() {
		return types.Object{}, fmt.Errorf("reading the %s network: %v", b.label, diags)
	}
	return obj, nil
}

func wifiBandSchema(b wifiBand) schema.SingleNestedAttribute {
	k := func(prefix string) string { return "`" + b.key(prefix) + "`" }
	security := storedString("The network's security ("+k("security_type")+"): "+quoted(enumNames(wifiSecurity))+". `wpa2wpa3` "+
		"(the page's \"WPA2/3 (2.4 & 5 GHz) & WPA3 (6 GHz)\") serves only while SON, the 6 GHz network and the 6 GHz radio are "+
		"on, when it and `wpa3` are the only choices; otherwise the choices are `wpa3`, `wpa2` and `open`. With SON on, "+
		"the 2.4 and 5 GHz networks have one security.", stringvalidator.OneOf(enumNames(wifiSecurity)...))
	if b == wifiBand6 {
		security = storedString("The network's security ("+k("security_type")+"): only `wpa3`, which the page shows and never "+
			"writes.", stringvalidator.OneOf(enumNames(wifiSecurity6G)...))
	}
	sonShared := " With SON on, every band has one."
	description := "The " + b.label + " network. Unset attributes are left as the router has them."
	if b == wifiBand6 {
		description += " The page changes the 6 GHz network's own settings only while the 6 GHz radio is on."
	}
	return schema.SingleNestedAttribute{
		MarkdownDescription: description,
		Optional:            true,
		Computed:            true,
		PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
		Attributes: map[string]schema.Attribute{
			"enabled": storedBool("Whether the network is on (" + k("wl_enable") + "). It can be turned on only while the " + b.label +
				" radio is on, as `cr1000_wifi_radio` sets it, or, with SON on, together with every other band while any radio is on."),
			"ssid": storedString("The network's name ("+k("wl_ssid")+"), 1 to 32 printable ASCII characters. With SON off it can be "+
				"changed only while the network and its radio are on; with SON on, only while some band's network is on."+sonShared,
				ssidValidators()...),
			"security": security,
			"broadcast": storedBool("Whether the network broadcasts its name (" + k("broadcast_enable") + ", stored as `0` when " +
				"broadcasting). The router turns WPS off for a 2.4 or 5 GHz network that doesn't broadcast." + sonShared),
			"group_key_enabled": storedBool("Whether the group key is updated periodically (" + k("groupkey_enable") + ")."),
			"group_key_interval": storedInt64("Seconds between group key updates ("+k("groupkey_time")+"), 900 to 259200.",
				int64validator.Between(900, 259200)),
			"wmm": storedBool("Wi-Fi QoS, WMM (" + k("qos_enable") + "; the router's `on` reads as `true`)."),
			"wmm_power_save": storedBool("WMM Power Save (" + k("qos_powersave") + ", `on` or `off`). It can be changed only " +
				"while WMM is on."),
			"mac_authentication": schema.SingleNestedAttribute{
				MarkdownDescription: "The network's MAC Authentication list, as the page's Edit list modal sets it." + sonShared,
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"enabled": storedBool("Whether the list applies, the Access List switch (`enable_mac" + b.suffix + "0`)."),
					"mode": storedString("Whether the list's devices are the only ones allowed (`allow`) or the ones denied "+
						"(`deny`), the Device Access switch (`wl_macmode"+b.suffix+"0`). It can be changed only while the list "+
						"applies.", stringvalidator.OneOf(enumNames(wifiMACMode)...)),
					"addresses": schema.SetAttribute{
						MarkdownDescription: "Up to 32 MAC addresses, as `AA:BB:CC:DD:EE:FF` in uppercase, as the page stores " +
							"them (`mac_lst" + b.suffix + "_0_0` to `_31`). `[]` means none.",
						ElementType: types.StringType,
						Optional:    true,
						Computed:    true,
						Validators: []validator.Set{
							setvalidator.SizeAtMost(wifiMACSlots),
							setvalidator.ValueStringsAre(stringvalidator.RegexMatches(wifiMACUpper, "must be a MAC address in uppercase, as AA:BB:CC:DD:EE:FF")),
						},
						PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
					},
				},
			},
		},
	}
}

// NewWifiResource returns `cr1000_wifi`.
func NewWifiResource() resource.Resource {
	attrs := map[string]schema.Attribute{
		"id": idAttribute(),
		"son_enabled": storedBool("Whether SON is on (`mesh_enable`). With SON on, the bands share one name, passphrase, " +
			"broadcast switch, MAC Authentication list and 2.4 and 5 GHz security, and a plan in which they differ is refused. " +
			"Turning SON on copies the 2.4 GHz network's to the other bands before the rest is written, as the page does."),
	}
	for _, b := range wifiBands {
		attrs[b.attr] = wifiBandSchema(b)
		name := "passphrase_" + strings.TrimPrefix(b.attr, "band_") + "_wo"
		attrs[name] = writeOnlyString(name, "The "+b.label+" network's passphrase (`"+b.key("sharedkey")+"`), 8 to 63 "+
			"printable ASCII characters, for a security other than `open`. With SON on, every band has one passphrase: the "+
			"passphrases given must be alike, and any one given is written to every band.", passphraseValidators()...)
		attrs[name+"_version"] = versionAttribute(name)
	}
	return &wifiPlanChecked[wifiModel]{
		singleton: &singleton[wifiModel]{
			name:  "wifi",
			what:  "the primary Wi-Fi network",
			pages: []string{wifiPrimaryPage},
			schema: schema.Schema{
				MarkdownDescription: "The router's primary Wi-Fi network on each band, as Wi-Fi > Primary Network sets it, with " +
					"each band's MAC Authentication list. The radios are `cr1000_wifi_radio`'s. The router has one: creating this " +
					"resource adopts its settings, and destroying it changes nothing. Turning the 6 GHz network on with SON on " +
					"also turns the IoT network on (`iot_enable`) and sets the 2.4 and 5 GHz radios' 802.11 modes to " +
					"`compatibility`, as the page does; declare `cr1000_wifi_iot` and `cr1000_wifi_radio` to depend on this " +
					"resource when they are to undo that.",
				Attributes: attrs,
			},
			read:     wifiRead,
			writes:   wifiWrites,
			validate: wifiValidate,
		},
		check: func(plan *wifiModel, diags *diag.Diagnostics) {
			if !wifiKnown(plan.SONEnabled) || !plan.SONEnabled.ValueBool() {
				return
			}
			bands, err := wifiPlanBands(plan)
			if err != nil {
				diags.AddError("Reading the plan", err.Error())
				return
			}
			wifiSplitErrors(bands, diags)
		},
	}
}

func wifiRead(p pages, prior *wifiModel) (*wifiModel, error) {
	m := &wifiModel{
		ID:                    keepID(prior.ID),
		SONEnabled:            p.flagValue(wifiPrimaryPage, "mesh_enable"),
		Passphrase24WOVersion: prior.Passphrase24WOVersion,
		Passphrase5WOVersion:  prior.Passphrase5WOVersion,
		Passphrase6WOVersion:  prior.Passphrase6WOVersion,
	}
	for _, b := range wifiBands {
		obj, err := wifiReadBand(p, b)
		if err != nil {
			return nil, err
		}
		*m.band(b) = obj
	}
	return m, nil
}

func wifiValidate(config *wifiModel, diags *diag.Diagnostics) {
	bands, err := wifiPlanBands(config)
	if err != nil {
		diags.AddError("Reading the configuration", err.Error())
		return
	}
	for _, pb := range bands {
		wo, _ := config.passphrase(pb.band)
		if wifiKnown(wo) {
			pb.passphrase, pb.passphraseDue = wo.ValueString(), true
		}
		if pb.passphraseDue && wifiKnown(pb.m.Security) && pb.m.Security.ValueString() == "open" {
			diags.AddAttributeError(path.Root("passphrase_"+strings.TrimPrefix(pb.band.attr, "band_")+"_wo"),
				"No passphrase without security", "The page hides the passphrase of a network whose security is `open`.")
		}
	}
	if !wifiKnown(config.SONEnabled) || !config.SONEnabled.ValueBool() {
		return
	}
	wifiSplitErrors(bands, diags)
	if err := wifiSharedPassphrase(bands); err != nil {
		diags.AddError("SON writes one passphrase to every band", err.Error()+".")
	}
}

func wifiWrites(p pages, plan, state, config *wifiModel) ([]client.Write, error) {
	const pg = wifiPrimaryPage
	bands, err := wifiPlanBands(plan)
	if err != nil {
		return nil, err
	}
	for _, pb := range bands {
		wo, _ := config.passphrase(pb.band)
		_, planVersion := plan.passphrase(pb.band)
		var stateVersion types.Int64
		if state != nil {
			_, v := state.passphrase(pb.band)
			stateVersion = *v
		}
		if writeOnlyDue(wo, *planVersion, stateVersion, state == nil) {
			pb.passphrase, pb.passphraseDue = wo.ValueString(), true
		}
	}
	routerSON := p.value(pg, "mesh_enable") == "1"
	son := routerSON
	if wifiKnown(plan.SONEnabled) {
		son = plan.SONEnabled.ValueBool()
	}
	if son {
		if splits := wifiSplits(bands); len(splits) > 0 {
			return nil, errors.New("with SON on, " + strings.Join(splits, ", and ") + wifiSplitReason)
		}
		if err := wifiSharedPassphrase(bands); err != nil {
			return nil, err
		}
	}
	if pb := bands[2]; wifiKnown(pb.m.Security) && p.has(pg, "security_type6G") && pb.m.Security.ValueString() != p.value(pg, "security_type6G") {
		return nil, fmt.Errorf("the router's 6 GHz security is %q, and the page never writes it", p.value(pg, "security_type6G"))
	}

	var out []client.Write
	cur := p
	sonChanges := son != routerSON
	if sonChanges {
		w, err := wifiSONWrite(cur, son, bands)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
		cur = wifiAfter(cur, w.Changes)
	}
	six := bands[2].m.Enabled
	sixChanges := wifiKnown(six) && cur.has(pg, "wl_enable6G") && wifiFlag(six.ValueBool()) != cur.value(pg, "wl_enable6G")
	save, err := wifiSaveWrite(cur, son, bands, sonChanges || sixChanges)
	if err != nil {
		return nil, err
	}
	if save != nil {
		out = append(out, *save)
		cur = wifiAfter(cur, save.Changes)
	}
	macs, err := wifiMACWrites(cur, son, bands)
	if err != nil {
		return nil, err
	}
	return append(out, macs...), nil
}

// wifiSONWrite is the SON switch's own request, as sonChange (163@51784)
// sends it.
func wifiSONWrite(p pages, on bool, bands []*wifiPlanBand) (client.Write, error) {
	const pg = wifiPrimaryPage
	get := func(k string) string { return p.value(pg, k) }
	c := newChanges(p)
	c.set(pg, "mesh_enable", wifiFlag(on))
	sec24, sec5 := get("security_type24G"), get("security_type5G_H")
	if on {
		// SON on copies the 2.4 GHz network's name, passphrase, broadcast
		// switch, security (not to 6 GHz) and MAC Authentication list to
		// the other bands.
		sec5 = sec24
		for _, bandSuffix := range []string{wifiBand5.suffix, wifiSecond5G, wifiBand6.suffix} {
			wifiSetIfPresent(c, pg, "wl_ssid"+bandSuffix, get("wl_ssid24G"))
			wifiSetIfPresent(c, pg, "sharedkey"+bandSuffix, get("sharedkey24G"))
			wifiSetIfPresent(c, pg, "broadcast_enable"+bandSuffix, get("broadcast_enable24G"))
			if bandSuffix == wifiSecond5G {
				wifiSetIfPresent(c, pg, "security_type"+bandSuffix, sec24)
			}
			wifiSetIfPresent(c, pg, "enable_mac"+bandSuffix+"0", get("enable_mac24G0"))
			wifiSetIfPresent(c, pg, "wl_macmode"+bandSuffix+"0", get("wl_macmode24G0"))
			for n := range wifiMACSlots {
				wifiSetIfPresent(c, pg, "mac_lst"+bandSuffix+"_0_"+strconv.Itoa(n), get("mac_lst24G_0_"+strconv.Itoa(n)))
			}
		}
	}
	if p.has(pg, "wl_enable6G") {
		// wifi6gFrontHaulChange(enable, false), 163@74250.
		allDevices := on && get("wl_enable6G") == "1" && get("Wireless_enable6G") == "1"
		var err error
		if sec24, err = wifiFronthaulSecurity(allDevices, sec24, bands[0]); err != nil {
			return client.Write{}, err
		}
		if sec5, err = wifiFronthaulSecurity(allDevices, sec5, bands[1]); err != nil {
			return client.Write{}, err
		}
		c.set(pg, "security_type24G", sec24)
		if allDevices {
			c.set(pg, "iot_enable", "1")
		}
		c.set(pg, "security_type5G_H", sec5)
	} else {
		c.set(pg, "security_type5G_H", sec5)
		if err := wifiSetMode(c, pg, wifiBand5, "anvhe"); err != nil {
			return client.Write{}, err
		}
	}
	changes := c.list()
	w := client.Write{Action: "ui_wireless_single", Changes: changes}
	if !on && len(changes) == 1 {
		if p.has(pg, "wl_enable6G") {
			w.Action, w.Params = "ui_wireless_singleradio", "3"
		} else {
			w.Action = "ui_son_disable"
		}
	}
	return w, nil
}

// wifiFronthaulSecurity is a band's security after wifi6gFrontHaulChange
// (163@72723): while the 6 GHz network serves every device, wpa3 stays and
// anything else becomes wpa2wpa3; otherwise wpa2wpa3 becomes the backup key's
// value, wifi_security_type_backup_<band>. The CR1000B has no backup keys, so
// the page writes an empty security there; this resource writes the planned
// security in its place, which must then be planned.
func wifiFronthaulSecurity(allDevices bool, current string, pb *wifiPlanBand) (string, error) {
	switch {
	case allDevices && current == "wpa3":
		return current, nil
	case allDevices:
		return "wpa2wpa3", nil
	case current != "wpa2wpa3":
		return current, nil
	case wifiKnown(pb.m.Security) && pb.m.Security.ValueString() != "wpa2wpa3":
		return pb.m.Security.ValueString(), nil
	}
	return "", fmt.Errorf("%s.security: wpa2wpa3 serves only while SON, the 6 GHz network and the 6 GHz radio are on, and "+
		"the page would replace it with a backup security this router doesn't keep: set it to wpa3, wpa2 or open", pb.band.attr)
}

// wifiSetBand changes a band's keys, of the suffix bandSuffix, to pb's plan: every
// key, or, with only shared, the ones SON's single row writes.
func wifiSetBand(c *changeSet, bandSuffix string, pb *wifiPlanBand, shared bool) {
	const pg = wifiPrimaryPage
	m := pb.m
	c.str(pg, "wl_ssid"+bandSuffix, m.SSID)
	if pb.passphraseDue {
		c.set(pg, "sharedkey"+bandSuffix, pb.passphrase)
	}
	c.inverted(pg, "broadcast_enable"+bandSuffix, m.Broadcast)
	if bandSuffix != wifiBand6.suffix {
		c.enum(pg, "security_type"+bandSuffix, m.Security, wifiSecurity)
	}
	if shared {
		return
	}
	c.flag(pg, "wl_enable"+bandSuffix, m.Enabled)
	c.flag(pg, "groupkey_enable"+bandSuffix, m.GroupKeyEnabled)
	c.int64(pg, "groupkey_time"+bandSuffix, m.GroupKeyInterval)
	wifiSetDecoded(c, pg, "qos_enable"+bandSuffix, m.WMM, wifiDecodeWMM, "1", "0")
	wifiSetDecoded(c, pg, "qos_powersave"+bandSuffix, m.WMMPowerSave, wifiDecodePowerSave, "on", "off")
}

// wifiSaveWrite is Apply Changes' request, as sendData (163@66955) sends
// it; nil when it changes nothing. gate is whether SON or the 6 GHz
// network's switch changes in this apply, which changes the security
// choices.
func wifiSaveWrite(p pages, son bool, bands []*wifiPlanBand, gate bool) (*client.Write, error) {
	const pg = wifiPrimaryPage
	get := func(k string) string { return p.value(pg, k) }
	c := newChanges(p)
	for _, pb := range bands {
		if p.has(pg, pb.band.key("wl_enable")) {
			wifiSetBand(c, pb.band.suffix, pb, false)
		}
	}
	// The second 5 GHz radio, where the router has one: SON's row writes it
	// the shared settings, and triband_mode 1 copies every 5 GHz setting to
	// it (163@67210).
	if triband := get("triband_mode") == "1"; p.has(pg, "wl_enable"+wifiSecond5G) && (son || triband) {
		wifiSetBand(c, wifiSecond5G, bands[1], !triband)
	}
	if err := wifiRefusals(c, son, bands); err != nil {
		return nil, err
	}

	// Turning the 6 GHz network on or off (163@70000).
	forced, extra := false, 0
	six := bands[2].m.Enabled
	if wifiKnown(six) && p.has(pg, "wl_enable6G") && wifiFlag(six.ValueBool()) != get("wl_enable6G") {
		if son && six.ValueBool() && get("Wireless_enable6G") == "1" {
			for _, pb := range bands[:2] {
				key := pb.band.key("security_type")
				if !wifiKnown(pb.m.Security) && wifiPending(c, pg, key) != "wpa3" {
					c.set(pg, key, "wpa2wpa3")
				}
			}
			for i, b := range []wifiBand{wifiBand24, wifiBand5} {
				mode := []string{"bgnhe", "anvhe"}[i]
				if get(b.key("Wireless_mode")) != mode {
					if err := wifiSetMode(c, pg, b, mode); err != nil {
						return nil, err
					}
					forced = true
				}
			}
			c.set(pg, "iot_enable", "1")
			extra |= wifiBand24.bit
		} else {
			for _, pb := range bands[:2] {
				if wifiPending(c, pg, pb.band.key("security_type")) == "wpa2wpa3" && !wifiKnown(pb.m.Security) {
					_, err := wifiFronthaulSecurity(false, "wpa2wpa3", pb)
					return nil, err
				}
			}
		}
	}

	// The Security select's choices, for a security that changes or whose
	// choices do.
	allDevices := son && wifiPending(c, pg, "wl_enable6G") == "1" && get("Wireless_enable6G") == "1"
	for _, pb := range bands[:2] {
		key := pb.band.key("security_type")
		final := wifiPending(c, pg, key)
		if final == get(key) && !gate {
			continue
		}
		if allDevices && final != "wpa3" && final != "wpa2wpa3" {
			return nil, fmt.Errorf("%s.security: with SON, the 6 GHz network and the 6 GHz radio on, the page offers only wpa3 "+
				"and wpa2wpa3", pb.band.attr)
		}
		if !allDevices && final == "wpa2wpa3" {
			return nil, fmt.Errorf("%s.security: wpa2wpa3 serves only while SON, the 6 GHz network and the 6 GHz radio are "+
				"on; set wpa3, wpa2 or open", pb.band.attr)
		}
	}

	if c.empty() {
		return nil, nil
	}
	changes := c.list()
	if forced {
		return &client.Write{Action: "ui_wireless_single", Changes: changes}, nil
	}
	return &client.Write{Action: "ui_wireless_singleradio", Params: strconv.Itoa(wifiBits(changes) | extra), Changes: changes}, nil
}

// wifiRefusals refuses what the page's disabled controls and its checks
// (saveButton, 163@57693) wouldn't let through.
func wifiRefusals(c *changeSet, son bool, bands []*wifiPlanBand) error {
	const pg = wifiPrimaryPage
	get := func(k string) string { return c.p.value(pg, k) }
	changes := func(key string) bool { return c.p.has(pg, key) && wifiPending(c, pg, key) != get(key) }
	radioOn := func(b wifiBand) bool { return get(b.key("Wireless_enable")) == "1" }
	// wifiEnable (163@76610): some band's network and radio are on.
	anyOn, anyOnAfter, anyRadio, allTurnOn := false, false, false, true
	for _, pb := range bands {
		b := pb.band
		if !c.p.has(pg, b.key("wl_enable")) {
			continue
		}
		anyRadio = anyRadio || radioOn(b)
		anyOn = anyOn || (get(b.key("wl_enable")) == "1" && radioOn(b))
		anyOnAfter = anyOnAfter || (wifiPending(c, pg, b.key("wl_enable")) == "1" && radioOn(b))
		allTurnOn = allTurnOn && wifiPending(c, pg, b.key("wl_enable")) == "1"
	}
	for _, pb := range bands {
		b := pb.band
		if !c.p.has(pg, b.key("wl_enable")) {
			continue
		}
		on := wifiPending(c, pg, b.key("wl_enable")) == "1"
		if on && get(b.key("wl_enable")) != "1" && !radioOn(b) && (!son || anyOn || !anyRadio || !allTurnOn) {
			return fmt.Errorf("the %s radio is off: turn it on with `cr1000_wifi_radio` before %s.enabled", b.label, b.attr)
		}
		named := changes(b.key("wl_ssid")) || changes(b.key("sharedkey"))
		if named && !son && (!on || !radioOn(b)) {
			return fmt.Errorf("with SON off, the page changes the %s network's name and passphrase only while the network and "+
				"its radio are on", b.label)
		}
		if named && son && !anyOnAfter {
			return errors.New("with SON on, the page changes the network's name and passphrase only while some band's network " +
				"and radio are on")
		}
		own := []string{"groupkey_enable", "groupkey_time", "qos_enable", "qos_powersave"}
		if !son {
			own = append(own, "broadcast_enable", "wl_ssid", "sharedkey")
		}
		if b == wifiBand6 && !radioOn(b) {
			for _, prefix := range own {
				if changes(b.key(prefix)) {
					return fmt.Errorf("the 6 GHz radio is off, and the page changes the 6 GHz network's settings only while it " +
						"is on: turn it on with `cr1000_wifi_radio` first")
				}
			}
		}
		if changes(b.key("qos_powersave")) && !wifiDecodeWMM(wifiPending(c, pg, b.key("qos_enable"))) && !wifiDecodeWMM(get(b.key("qos_enable"))) {
			return fmt.Errorf("%s.wmm_power_save: the page changes WMM Power Save only while WMM is on", b.attr)
		}
		security := wifiPending(c, pg, b.key("security_type"))
		if pb.passphraseDue && security == "open" {
			return fmt.Errorf("%s: the page hides the passphrase of a network whose security is open", b.attr)
		}
		if security != "open" && (changes(b.key("security_type")) || changes(b.key("sharedkey"))) &&
			!wifiPassphraseOK(wifiPending(c, pg, b.key("sharedkey"))) {
			return fmt.Errorf("%s: a security other than open takes a passphrase of 8 to 63 printable ASCII characters, and the "+
				"router's isn't one: give passphrase_%s_wo", b.attr, strings.TrimPrefix(b.attr, "band_"))
		}
	}
	return nil
}

// wifiSharedMAC is the MAC Authentication list SON's single row edits, from
// whichever bands plan it (they agree, as wifiSplits checks).
func wifiSharedMAC(bands []*wifiPlanBand) *wifiPlanBand {
	out := &wifiPlanBand{band: wifiBand24}
	for _, pb := range bands {
		if !wifiKnown(out.mac.Enabled) {
			out.mac.Enabled = pb.mac.Enabled
		}
		if !wifiKnown(out.mac.Mode) {
			out.mac.Mode = pb.mac.Mode
		}
		if !out.addressesKnown {
			out.addresses, out.addressesKnown = pb.addresses, pb.addressesKnown
		}
	}
	return out
}

// wifiSetMAC changes a band's MAC Authentication list to pb's plan, as
// updateMacFilter writes it: the addresses in slots 0 up, the rest empty.
func wifiSetMAC(c *changeSet, bandSuffix string, pb *wifiPlanBand) error {
	const pg = wifiPrimaryPage
	c.flag(pg, "enable_mac"+bandSuffix+"0", pb.mac.Enabled)
	c.enum(pg, "wl_macmode"+bandSuffix+"0", pb.mac.Mode, wifiMACMode)
	if pb.addressesKnown {
		current := wifiSlotList(c.p, pg, "mac_lst"+bandSuffix+"_0_", 0, wifiMACSlots)
		have := append([]string(nil), current...)
		sort.Strings(have)
		if strings.Join(have, ",") != strings.Join(pb.addresses, ",") {
			list := wifiRepack(current, pb.addresses)
			for n := range wifiMACSlots {
				v := ""
				if n < len(list) {
					v = list[n]
				}
				wifiSetIfPresent(c, pg, "mac_lst"+bandSuffix+"_0_"+strconv.Itoa(n), v)
			}
		}
	}
	// The Device Access switch is disabled while the Access List switch is
	// off; the modal may change it and then turn the list off.
	key, enable := "wl_macmode"+bandSuffix+"0", "enable_mac"+bandSuffix+"0"
	if c.p.has(pg, key) && wifiPending(c, pg, key) != c.p.value(pg, key) &&
		wifiPending(c, pg, enable) != "1" && c.p.value(pg, enable) != "1" {
		return fmt.Errorf("%s.mac_authentication.mode: the page changes the Device Access switch only while the list applies", pb.band.attr)
	}
	return nil
}

// wifiCopyMAC copies one band's MAC Authentication list, as c leaves it, to
// another's keys, where the router has them.
func wifiCopyMAC(c *changeSet, from, to string) {
	const pg = wifiPrimaryPage
	wifiSetIfPresent(c, pg, "enable_mac"+to+"0", wifiPending(c, pg, "enable_mac"+from+"0"))
	wifiSetIfPresent(c, pg, "wl_macmode"+to+"0", wifiPending(c, pg, "wl_macmode"+from+"0"))
	for n := range wifiMACSlots {
		wifiSetIfPresent(c, pg, "mac_lst"+to+"_0_"+strconv.Itoa(n), wifiPending(c, pg, "mac_lst"+from+"_0_"+strconv.Itoa(n)))
	}
}

// wifiMACWrites are the MAC Authentication modal's requests
// (updateMacFilter, app.js@103586): with SON on, one "master" request that
// sets the 2.4 GHz list and copies it to every band; else one per band whose
// list changes.
func wifiMACWrites(p pages, son bool, bands []*wifiPlanBand) ([]client.Write, error) {
	const pg = wifiPrimaryPage
	has6G := p.has(pg, "wl_enable6G")
	if son {
		c := newChanges(p)
		if err := wifiSetMAC(c, wifiBand24.suffix, wifiSharedMAC(bands)); err != nil {
			return nil, err
		}
		for _, bandSuffix := range []string{wifiBand5.suffix, wifiSecond5G, wifiBand6.suffix} {
			wifiCopyMAC(c, wifiBand24.suffix, bandSuffix)
		}
		if c.empty() {
			return nil, nil
		}
		params := "7"
		if !has6G {
			params = "3"
		}
		return []client.Write{{Action: "ui_wireless_singleradio", Params: params, Changes: c.list()}}, nil
	}
	var out []client.Write
	for _, pb := range bands {
		b := pb.band
		if !p.has(pg, "enable_mac"+b.suffix+"0") {
			continue
		}
		c := newChanges(p)
		if err := wifiSetMAC(c, b.suffix, pb); err != nil {
			return nil, err
		}
		bits := b.bit
		if b == wifiBand5 && p.value(pg, "triband_mode") == "1" {
			wifiCopyMAC(c, b.suffix, wifiSecond5G)
			bits |= 4 // the second 5 GHz radio's bit
		}
		if c.empty() {
			continue
		}
		if b == wifiBand6 && p.value(pg, "Wireless_enable6G") != "1" {
			return nil, errors.New("the 6 GHz radio is off, and the page edits the 6 GHz MAC Authentication list only while it " +
				"is on: turn it on with `cr1000_wifi_radio` first")
		}
		out = append(out, client.Write{Action: "ui_wireless_singleradio", Params: strconv.Itoa(bits), Changes: c.list()})
	}
	return out, nil
}
