// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The LED Brightness page (System > LED Brightness, chunk 4661) edits
// cgi_router_led.js's router_led_dim and router_led_timer, and saves them with
// no action, waiting 5 s.
const ledPage = "router_led"

// ledBrightness maps the page's slider, 0 %, 50 % and 100 %, to
// router_led_dim.
var ledBrightness = map[string]string{"off": "off", "dim": "dim", "on": "on"}

type ledModel struct {
	ID             types.String `tfsdk:"id"`
	Brightness     types.String `tfsdk:"brightness"`
	TimeoutMinutes types.Int64  `tfsdk:"timeout_minutes"`
}

// NewLEDResource returns `cr1000_led`.
func NewLEDResource() resource.Resource {
	return &singleton[ledModel]{
		name:  "led",
		what:  "the LED settings",
		pages: []string{ledPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's LED, as System > LED Brightness sets it. The router has one: " +
				"creating this resource adopts its settings, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"brightness": storedString("The LED's brightness: "+quoted(enumNames(ledBrightness))+" (the page's 0 %, 50 % and 100 %).",
					stringvalidator.OneOf(enumNames(ledBrightness)...)),
				"timeout_minutes": storedInt64("Minutes after which the LED turns off: 1, 5, 10, 15, 20 or 30, or 0 for never.",
					int64validator.OneOf(0, 1, 5, 10, 15, 20, 30)),
			},
		},
		read: func(p pages, prior *ledModel) (*ledModel, error) {
			timeout, err := p.int64Value(ledPage, "router_led_timer")
			if err != nil {
				return nil, err
			}
			return &ledModel{
				ID:             keepID(prior.ID),
				Brightness:     p.enumValue(ledPage, "router_led_dim", ledBrightness),
				TimeoutMinutes: timeout,
			}, nil
		},
		writes: func(p pages, plan, _, _ *ledModel) ([]client.Write, error) {
			c := newChanges(p)
			c.enum(ledPage, "router_led_dim", plan.Brightness, ledBrightness)
			c.int64(ledPage, "router_led_timer", plan.TimeoutMinutes)
			if c.empty() {
				return nil, nil
			}
			return []client.Write{{Changes: c.list(), Wait: 5 * time.Second}}, nil
		},
	}
}
