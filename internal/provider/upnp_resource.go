// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Universal Plug & Play page (Devices > Universal Plug & Play, chunk
// 2151) edits cgi_upnp.js's upnp_enable and upnp_autoclean, two independent
// boxes, and saves them with action ui_upnp, waiting 5 s (2151@5546). The
// page writes the numbers 1 and 0, which reach the form as "1" and "0".
const upnpPage = "upnp"

type upnpModel struct {
	ID               types.String `tfsdk:"id"`
	Enabled          types.Bool   `tfsdk:"enabled"`
	AutomaticCleanup types.Bool   `tfsdk:"automatic_cleanup"`
}

// NewUPnPResource returns `cr1000_upnp`.
func NewUPnPResource() resource.Resource {
	return &singleton[upnpModel]{
		name:  "upnp",
		what:  "the UPnP settings",
		pages: []string{upnpPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's UPnP, as Devices > Universal Plug & Play sets it. The port mappings " +
				"devices make through UPnP are not configuration, and this resource doesn't manage them. The router " +
				"has one: creating this resource adopts its settings, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id":      idAttribute(),
				"enabled": storedBool("Whether UPnP is on (`upnp_enable`)."),
				"automatic_cleanup": storedBool("Whether old, unused UPnP services are cleaned up automatically " +
					"(`upnp_autoclean`), which the page lets be set while UPnP is off."),
			},
		},
		read: func(p pages, prior *upnpModel) (*upnpModel, error) {
			return &upnpModel{
				ID:               keepID(prior.ID),
				Enabled:          p.flagValue(upnpPage, "upnp_enable"),
				AutomaticCleanup: p.flagValue(upnpPage, "upnp_autoclean"),
			}, nil
		},
		writes: func(p pages, plan, _, _ *upnpModel) ([]client.Write, error) {
			c := newChanges(p)
			c.flag(upnpPage, "upnp_enable", plan.Enabled)
			c.flag(upnpPage, "upnp_autoclean", plan.AutomaticCleanup)
			if c.empty() {
				return nil, nil
			}
			return []client.Write{{Action: "ui_upnp", Changes: c.list(), Wait: 5 * time.Second}}, nil
		},
	}
}
