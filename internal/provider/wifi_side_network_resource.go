// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Guest Network and IoT Network pages (Wi-Fi > Guest Network, chunk
// 9520; Wi-Fi > IoT Network, chunk 2194) are one page with two prefixes:
// cgi_wifi_guest.js's guest_enable, guest_ssid, guest_password and
// guest_security, and cgi_wifi_iot.js's iot_*. Both are 2.4 GHz networks, and
// both save with action ui_wireless_singleradio and action_params 1, the
// 2.4 GHz radio, waiting for the answer.

// sideSecurity is the Security select's options.
var sideSecurity = map[string]string{"wpa2": "wpa2", "open": "open"}

// ssidValidators are the pages' SSID check (uD): 1 to 32 printable ASCII
// characters.
func ssidValidators() []validator.String {
	return []validator.String{
		stringvalidator.LengthBetween(1, 32),
		stringvalidator.RegexMatches(regexp.MustCompile(`^[\x20-\x7e]+$`), "must be printable ASCII"),
	}
}

// passphraseValidators are the pages' passphrase check (M$): 8 to 63
// printable ASCII characters, checked without showing the passphrase.
func passphraseValidators() []validator.String {
	return []validator.String{secretText(8, 63)}
}

type sideNetworkModel struct {
	ID                  types.String `tfsdk:"id"`
	Enabled             types.Bool   `tfsdk:"enabled"`
	SSID                types.String `tfsdk:"ssid"`
	Security            types.String `tfsdk:"security"`
	PassphraseWO        types.String `tfsdk:"passphrase_wo"`
	PassphraseWOVersion types.Int64  `tfsdk:"passphrase_wo_version"`
}

// NewWifiGuestResource returns `cr1000_wifi_guest`.
func NewWifiGuestResource() resource.Resource {
	return newSideNetworkResource("wifi_guest", "wifi_guest", "guest", "the guest network", "Wi-Fi > Guest Network")
}

// NewWifiIoTResource returns `cr1000_wifi_iot`.
func NewWifiIoTResource() resource.Resource {
	return newSideNetworkResource("wifi_iot", "wifi_iot", "iot", "the IoT network", "Wi-Fi > IoT Network")
}

func newSideNetworkResource(name, page, prefix, what, menu string) resource.Resource {
	key := func(s string) string { return prefix + "_" + s }
	return &singleton[sideNetworkModel]{
		name:  name,
		what:  what,
		pages: []string{page},
		schema: schema.Schema{
			MarkdownDescription: "The router's " + what[4:] + ", a 2.4 GHz Wi-Fi network, as " + menu + " sets it. " +
				"The router has one: creating this resource adopts its settings, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"enabled": storedBool("Whether the network is on (`" + key("enable") + "`). It can be turned on only " +
					"while the 2.4 GHz radio is on, as `cr1000_wifi_radio` sets it."),
				"ssid": storedString("The network's name (`"+key("ssid")+"`).", ssidValidators()...),
				"security": storedString("The network's security (`"+key("security")+"`): "+quoted(enumNames(sideSecurity))+".",
					stringvalidator.OneOf(enumNames(sideSecurity)...)),
				"passphrase_wo": writeOnlyString("passphrase_wo", "The network's passphrase (`"+key("password")+"`), "+
					"8 to 63 printable ASCII characters.", passphraseValidators()...),
				"passphrase_wo_version": versionAttribute("passphrase_wo"),
			},
		},
		read: func(p pages, prior *sideNetworkModel) (*sideNetworkModel, error) {
			return &sideNetworkModel{
				ID:                  keepID(prior.ID),
				Enabled:             p.flagValue(page, key("enable")),
				SSID:                p.stringValue(page, key("ssid")),
				Security:            p.enumValue(page, key("security"), sideSecurity),
				PassphraseWOVersion: prior.PassphraseWOVersion,
			}, nil
		},
		writes: func(p pages, plan, state, config *sideNetworkModel) ([]client.Write, error) {
			c := newChanges(p)
			c.flag(page, key("enable"), plan.Enabled)
			c.str(page, key("ssid"), plan.SSID)
			c.enum(page, key("security"), plan.Security, sideSecurity)
			var stateVersion types.Int64
			if state != nil {
				stateVersion = state.PassphraseWOVersion
			}
			if writeOnlyDue(config.PassphraseWO, plan.PassphraseWOVersion, stateVersion, state == nil) {
				c.str(page, key("password"), config.PassphraseWO)
			}
			if c.empty() {
				return nil, nil
			}
			// The page refuses to turn the network on while the radio is off
			// (check24gRadio).
			if plan.Enabled.ValueBool() && p.value(page, key("enable")) != "1" && p.value(page, "Wireless_enable24G") == "0" {
				return nil, errors.New("the 2.4 GHz radio is off: turn it on with `cr1000_wifi_radio` before the " + what[4:])
			}
			return []client.Write{{Action: "ui_wireless_singleradio", Params: "1", Changes: c.list()}}, nil
		},
	}
}
