// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Helpers the System menu's resources and `cr1000_device` share.

// rooms are the locations both System Settings' Location select and Device
// Settings' Location select offer (chunk 917's room_type, chunk 7331's
// room_type), label = value.
var rooms = []string{
	"Kitchen", "Family Room", "Living Room", "Office", "Basement", "Bedroom1", "Bedroom2", "Bedroom3", "Bedroom4",
	"Master Bedroom", "Den", "Game Room", "Great Room", "Guest Room", "Bathroom", "Bathroom1", "Bathroom2",
}

// ipv4Address is a dotted-quad IPv4 address, each field 0 to 255, as the
// interface's iP check takes four fields.
var ipv4Address = regexp.MustCompile(`^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$`)

// storedStringList is an optional list setting left as the router has it
// when unset.
func storedStringList(description string, validators ...validator.List) schema.ListAttribute {
	return schema.ListAttribute{
		MarkdownDescription: description,
		ElementType:         types.StringType,
		Optional:            true,
		Computed:            true,
		Validators:          validators,
		PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()},
	}
}

// known reports whether a planned value is set: neither null nor unknown.
func known(v interface {
	IsNull() bool
	IsUnknown() bool
},
) bool {
	return !v.IsNull() && !v.IsUnknown()
}
