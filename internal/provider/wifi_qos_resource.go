// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"slices"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// Wi-Fi Traffic Prioritization (Devices > Wi-Fi Traffic Prioritization,
// chunk 6659, and its modal in app.js) lists cgi_wifi_qos.js's qos_mac_1 to
// qos_mac_3, the prioritized devices in priority order, each with
// qos_disable<n> "0" for a used slot and "1" for an empty one. Its Apply
// (apply_qos, app.js@122186) and Remove (remove_qos, 6659@5365) write the
// whole list packed into the first slots, with action ui_qosGaming, and wait
// 3 s. qos_all_disable<n> is on the page, but no page reads or writes it.
const wifiQoSPage = "wifi_qos"

// wifiQoSSlots is how many devices the list holds.
const wifiQoSSlots = 3

type wifiQoSModel struct {
	ID      types.String `tfsdk:"id"`
	Devices types.List   `tfsdk:"devices"`
}

// NewWifiQoSResource returns `cr1000_wifi_qos`.
func NewWifiQoSResource() resource.Resource {
	return &singleton[wifiQoSModel]{
		name:  "wifi_qos",
		what:  "the Wi-Fi traffic prioritization",
		pages: []string{wifiQoSPage},
		schema: schema.Schema{
			MarkdownDescription: "The devices whose Wi-Fi traffic the router prioritizes, as Devices > Wi-Fi Traffic " +
				"Prioritization lists them: every one, so that `devices = []` keeps the list empty. The router has one list: " +
				"creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"devices": schema.ListAttribute{
					MarkdownDescription: "Up to three devices' MAC addresses, the highest priority first (`qos_mac_1` to " +
						"`qos_mac_3`), as `aa:bb:cc:dd:ee:ff` in lowercase, as the page takes them from the known devices. The " +
						"page offers only known devices that aren't extenders or on the guest or IoT network.",
					ElementType: types.StringType,
					Required:    true,
					Validators: []validator.List{
						listvalidator.SizeAtMost(wifiQoSSlots),
						listvalidator.UniqueValues(),
						listvalidator.ValueStringsAre(stringvalidator.RegexMatches(wifiMACLower, "must be a MAC address in lowercase, as aa:bb:cc:dd:ee:ff")),
					},
				},
			},
		},
		read: func(p pages, prior *wifiQoSModel) (*wifiQoSModel, error) {
			devices := wifiSlotList(p, wifiQoSPage, "qos_mac_", 1, wifiQoSSlots)
			return &wifiQoSModel{
				ID:      keepID(prior.ID),
				Devices: types.ListValueMust(types.StringType, wifiStringValues(devices)),
			}, nil
		},
		writes: func(p pages, plan, _, _ *wifiQoSModel) ([]client.Write, error) {
			want, ok, err := wifiStrings(plan.Devices)
			if err != nil || !ok {
				return nil, err
			}
			if slices.Equal(want, wifiSlotList(p, wifiQoSPage, "qos_mac_", 1, wifiQoSSlots)) {
				return nil, nil
			}
			c := newChanges(p)
			for n := 1; n <= wifiQoSSlots; n++ {
				mac, disable := "", "1"
				if n <= len(want) {
					mac, disable = want[n-1], "0"
				}
				c.set(wifiQoSPage, "qos_mac_"+strconv.Itoa(n), mac)
				c.set(wifiQoSPage, "qos_disable"+strconv.Itoa(n), disable)
			}
			if c.empty() {
				return nil, nil
			}
			return []client.Write{{Action: "ui_qosGaming", Changes: c.list(), Wait: 3 * time.Second}}, nil
		},
	}
}
