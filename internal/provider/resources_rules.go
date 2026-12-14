// SPDX-License-Identifier: MPL-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/resource"

// rulesResources are the rule tables of Security & Firewall's port
// forwarding, IPv6 pinholes and port triggering pages and Network Settings'
// static NAT page, with the named port rules (services) they share.
var rulesResources = []func() resource.Resource{
	NewServicesResource,
	NewPortForwardsResource,
	NewPinholesResource,
	NewPortTriggersResource,
	NewStaticNATResource,
}
