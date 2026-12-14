// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Wi-Fi Protected Setup (Wi-Fi > WPS, chunk 8821) edits cgi_wifi_wps.js's
// wps_24g_enable, wps_5gh_enable and wps_5gl_enable (one switch for all,
// on when any is "1"; the CR1000B has no wps_5gl_enable), which apply at once
// with action ui_wps_restart (wpsEnableUpdate, 8821@8047), and
// wps_pin_router_enable ("allow" or "deny"), the "Enable router's PIN"
// checkbox the page shows only while WPS is on, which applies at once with
// ui_wireless_single (routerPinSwitch, 8821@9892). Each waits for the
// router's answer, as the page does.
//
// Start WPS (ui_wps_pbc) and Register a client's PIN (ui_wps_sta_pin) are
// actions, not settings, and aren't offered; the router's own PIN, ROD
// wpspin, is read-only.
const wifiWPSPage = "wifi_wps"

// wifiWPSKeys are the WPS switch's keys.
var wifiWPSKeys = []string{"wps_24g_enable", "wps_5gh_enable", "wps_5gl_enable"}

type wifiWPSModel struct {
	ID               types.String `tfsdk:"id"`
	Enabled          types.Bool   `tfsdk:"enabled"`
	RouterPINEnabled types.Bool   `tfsdk:"router_pin_enabled"`
}

// NewWifiWPSResource returns `cr1000_wifi_wps`.
func NewWifiWPSResource() resource.Resource {
	return &singleton[wifiWPSModel]{
		name:  "wifi_wps",
		what:  "the WPS settings",
		pages: []string{wifiWPSPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's Wi-Fi Protected Setup settings, as Wi-Fi > WPS sets them. Pairing a device is " +
				"an action, not a setting, and isn't offered. The router has one set: creating this resource adopts them, and " +
				"destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"enabled": storedBool("Whether WPS is on (`wps_24g_enable` and `wps_5gh_enable`, set alike; `true` when any is " +
					"on, as the page shows it). The router keeps WPS off for a network that doesn't broadcast its name."),
				"router_pin_enabled": storedBool("Whether a device may pair by entering the router's PIN " +
					"(`wps_pin_router_enable`, `allow` or `deny`). It can be changed only while WPS is on, as the page shows " +
					"it only then."),
			},
		},
		read: func(p pages, prior *wifiWPSModel) (*wifiWPSModel, error) {
			pin := types.BoolNull()
			if p.has(wifiWPSPage, "wps_pin_router_enable") {
				pin = types.BoolValue(p.value(wifiWPSPage, "wps_pin_router_enable") == "allow")
			}
			return &wifiWPSModel{
				ID:               keepID(prior.ID),
				Enabled:          wifiAnyOn(p, wifiWPSPage, wifiWPSKeys),
				RouterPINEnabled: pin,
			}, nil
		},
		writes: func(p pages, plan, _, _ *wifiWPSModel) ([]client.Write, error) {
			const pg = wifiWPSPage
			var wps, pin *client.Write
			on := wifiAnyOn(p, pg, wifiWPSKeys).ValueBool()
			if wifiKnown(plan.Enabled) && on != plan.Enabled.ValueBool() {
				c := newChanges(p)
				for _, k := range wifiWPSKeys {
					wifiSetIfPresent(c, pg, k, wifiFlag(plan.Enabled.ValueBool()))
				}
				wps = &client.Write{Action: "ui_wps_restart", Changes: c.list()}
			}
			if v := plan.RouterPINEnabled; wifiKnown(v) && (p.value(pg, "wps_pin_router_enable") == "allow") != v.ValueBool() {
				c := newChanges(p)
				c.set(pg, "wps_pin_router_enable", map[bool]string{true: "allow", false: "deny"}[v.ValueBool()])
				pin = &client.Write{Action: "ui_wireless_single", Changes: c.list()}
			}
			switch {
			case pin == nil && wps == nil:
				return nil, nil
			case pin == nil:
				return []client.Write{*wps}, nil
			case wps == nil && !on:
				return nil, errors.New("router_pin_enabled: the page shows the router's PIN only while WPS is on")
			case wps == nil:
				return []client.Write{*pin}, nil
			case on:
				// Change the PIN while WPS is still on, then turn it off.
				return []client.Write{*pin, *wps}, nil
			}
			return []client.Write{*wps, *pin}, nil
		},
	}
}
