// SPDX-License-Identifier: MPL-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/resource"

// networkResources are Network Settings' DNS, dynamic DNS, DHCP and routing pages'.
var networkResources = []func() resource.Resource{
	NewDNSResource,
	NewDynamicDNSResource,
	NewDHCPResource,
	NewDHCPReservationsResource,
	NewRoutingResource,
}
