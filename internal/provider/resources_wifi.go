// SPDX-License-Identifier: MPL-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/resource"

// wifiResources are the Wi-Fi menu's.
var wifiResources = []func() resource.Resource{
	NewWifiResource,
	NewWifiRadioResource,
	NewWifiWPSResource,
	NewWifiQoSResource,
	NewWifiGuestResource,
	NewWifiIoTResource,
}
