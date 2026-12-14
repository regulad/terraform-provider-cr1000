// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"errors"
	"regexp"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Coax Settings page (Network Settings > Network Connections > Coax
// Settings, chunk 6412) edits cgi_net_connections.js's coax_mtu_enable,
// coax_mtu, moca_pw_enable0 and moca_password0, the LAN coax (MoCA) link's
// privacy and its password, and saves them with action ui_mtu_settings,
// waiting 3 s (SaveSettings, [6412@9659]). The password is written only with
// privacy on; turning privacy off leaves it as stored. The router serves it in
// plaintext, so it is a write-only attribute here.

// coaxPasswordPattern is the page's password check ([6412@11458]): 12 to 17
// digits.
var coaxPasswordPattern = regexp.MustCompile(`^[0-9]{12,17}$`)

type coaxModel struct {
	ID                types.String `tfsdk:"id"`
	MTUMode           types.String `tfsdk:"mtu_mode"`
	MTU               types.Int64  `tfsdk:"mtu"`
	PrivacyEnabled    types.Bool   `tfsdk:"privacy_enabled"`
	PasswordWO        types.String `tfsdk:"password_wo"`
	PasswordWOVersion types.Int64  `tfsdk:"password_wo_version"`
}

// NewCoaxResource returns `cr1000_coax`.
func NewCoaxResource() resource.Resource {
	attrs := map[string]schema.Attribute{
		"id": idAttribute(),
		"privacy_enabled": storedBool("Whether the coax link's privacy is on (`moca_pw_enable0`): MoCA devices then " +
			"need the password to join. Turning it on needs a valid password, given in `password_wo` or already " +
			"stored."),
		"password_wo": writeOnlyString("password_wo", "The coax link's privacy password (`moca_password0`), 12 to 17 "+
			"digits, written only with privacy on.",
			connCheck{what: "12 to 17 digits", ok: coaxPasswordPattern.MatchString, secret: true}),
		"password_wo_version": versionAttribute("password_wo"),
	}
	connMTUAttributes(attrs, "coax")
	return &singleton[coaxModel]{
		name:  "coax",
		what:  "the coax settings",
		pages: []string{connPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's LAN coax (MoCA) MTU and privacy, as Network Settings > Network " +
				"Connections > Coax Settings sets them. The router has one: creating this resource adopts its " +
				"settings, and destroying it changes nothing.",
			Attributes: attrs,
		},
		read: func(p pages, prior *coaxModel) (*coaxModel, error) {
			mode, mtu, err := connReadMTU(p, "coax")
			if err != nil {
				return nil, err
			}
			return &coaxModel{
				ID:                keepID(prior.ID),
				MTUMode:           mode,
				MTU:               mtu,
				PrivacyEnabled:    p.flagValue(connPage, "moca_pw_enable0"),
				PasswordWOVersion: prior.PasswordWOVersion,
			}, nil
		},
		validate: func(config *coaxModel, diags *diag.Diagnostics) {
			connValidateMTU(config.MTUMode, config.MTU, diags)
			if connKnown(config.PrivacyEnabled) && !config.PrivacyEnabled.ValueBool() && connKnown(config.PasswordWO) {
				diags.AddAttributeError(path.Root("password_wo"), "Password without privacy",
					"The page writes the password only with privacy_enabled = true.")
			}
		},
		modifyPlan: func(plan, state *coaxModel) {
			if connLeft(plan.MTUMode, connStateString(state, func(m *coaxModel) types.String { return m.MTUMode }), "manual") {
				plan.MTU = types.Int64Null()
			}
		},
		writes: func(p pages, plan, state, config *coaxModel) ([]client.Write, error) {
			c := newChanges(p)
			if err := connWriteMTU(c, p, "coax", plan.MTUMode, plan.MTU); err != nil {
				return nil, err
			}
			var stateVersion types.Int64
			if state != nil {
				stateVersion = state.PasswordWOVersion
			}
			due := writeOnlyDue(config.PasswordWO, plan.PasswordWOVersion, stateVersion, state == nil)
			privacy := p.value(connPage, "moca_pw_enable0") == "1"
			if connKnown(plan.PrivacyEnabled) {
				privacy = plan.PrivacyEnabled.ValueBool()
			}
			if privacy {
				c.set(connPage, "moca_pw_enable0", "1")
				if due {
					c.str(connPage, "moca_password0", config.PasswordWO)
				}
			} else {
				if due && config.PasswordWO.ValueString() != p.value(connPage, "moca_password0") {
					return nil, errors.New("the page writes password_wo only with privacy on: set privacy_enabled = true")
				}
				c.set(connPage, "moca_pw_enable0", "0")
			}
			if c.empty() {
				return nil, nil
			}
			// The page refuses privacy without a valid password
			// (examine_Moca_setting_data, [6412@11458]); the message names
			// no value.
			if privacy && !due && !coaxPasswordPattern.MatchString(p.value(connPage, "moca_password0")) {
				return nil, errors.New("privacy needs a password of 12 to 17 digits, and the router's isn't one: set password_wo")
			}
			return []client.Write{{Action: "ui_mtu_settings", Changes: c.list(), Wait: 3 * time.Second}}, nil
		},
	}
}
