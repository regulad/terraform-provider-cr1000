// SPDX-License-Identifier: MPL-2.0

package provider

import "github.com/hashicorp/terraform-plugin-framework/resource"

// systemResources are the System menu's, and Devices' per-device settings.
var systemResources = []func() resource.Resource{
	NewLEDResource,
	NewDateTimeResource,
	NewRemoteAdminResource,
	NewSystemResource,
	NewDeviceResource,
}
