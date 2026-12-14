// SPDX-License-Identifier: MPL-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/resource"

// connectionResources are Network Settings' network connection pages (LAN,
// WAN, Ethernet, coax, port speeds, MAC cloning) and IPv6 page.
var connectionResources = []func() resource.Resource{
	NewLANResource,
	NewWANResource,
	NewEthernetResource,
	NewCoaxResource,
	NewIPv6Resource,
}
