// SPDX-License-Identifier: MPL-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/resource"

// The resources, by the web interface's menus. Each menu's file lists its
// own: resources_<menu>.go.
func allResources() []func() resource.Resource {
	var all []func() resource.Resource
	for _, menu := range [][]func() resource.Resource{
		wifiResources, firewallResources, rulesResources, networkResources, connectionResources, systemResources,
	} {
		all = append(all, menu...)
	}
	return all
}
