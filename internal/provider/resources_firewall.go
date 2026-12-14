// SPDX-License-Identifier: MPL-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/resource"

// firewallResources are the Security & Firewall menu's settings pages, the
// schedule, network object and access control tables, Devices > Universal
// Plug & Play and Devices > Parental Controls.
var firewallResources = []func() resource.Resource{
	NewSchedulesResource,
	NewFirewallResource,
	NewDMZResource,
	NewFirewallLogResource,
	NewUPnPResource,
	NewNetworkObjectsResource,
	NewAccessControlsResource,
	NewParentalControlsResource,
}
