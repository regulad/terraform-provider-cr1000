// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// singleton is a resource for one settings page of the router, or one rule
// table, of which a router has exactly one: creating it adopts what the
// router has and writes what the plan changes, importing it takes any ID, and
// destroying it only removes it from state.
//
// M is the resource's model, whose ID field is the id attribute. read fills
// one from the router's data pages; writes returns the requests that turn the
// router's settings into the plan's, as the settings page would send them,
// with config holding the write-only values and state the prior state (nil
// while creating); pages are the data pages read needs.
type singleton[M any] struct {
	client *client.Client
	name   string // the type name, without the provider's prefix
	what   string // for messages, such as "the guest network"
	schema schema.Schema
	pages  []string
	read   func(p pages, prior *M) (*M, error)
	writes func(p pages, plan, state, config *M) ([]client.Write, error)
	// validate, when set, checks a configuration. Values not yet known are
	// left for the plan.
	validate func(config *M, diags *diag.Diagnostics)
	// modifyPlan, when set, adjusts a plan, with state nil while creating.
	modifyPlan func(plan, state *M)
}

var (
	_ resource.Resource                   = &singleton[struct{}]{}
	_ resource.ResourceWithImportState    = &singleton[struct{}]{}
	_ resource.ResourceWithValidateConfig = &singleton[struct{}]{}
	_ resource.ResourceWithModifyPlan     = &singleton[struct{}]{}
)

// singletonID is the id a singleton reads with no id before it.
const singletonID = "cr1000"

// idAttribute is the computed id every singleton has.
func idAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: "`" + singletonID + "`, or the ID it was imported with.",
		Computed:            true,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

// keepID is the id read gives a model: the prior one, or singletonID.
func keepID(prior types.String) types.String {
	if prior.IsNull() || prior.IsUnknown() || prior.ValueString() == "" {
		return types.StringValue(singletonID)
	}
	return prior
}

func (r *singleton[M]) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.name
}

func (r *singleton[M]) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = r.schema
}

func (r *singleton[M]) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = clientFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *singleton[M]) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	if r.validate == nil {
		return
	}
	var config M
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.validate(&config, &resp.Diagnostics)
}

func (r *singleton[M]) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.modifyPlan == nil || req.Plan.Raw.IsNull() {
		return // Nothing to adjust, or destroying.
	}
	var plan M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	var state *M
	if !req.State.Raw.IsNull() {
		state = new(M)
		resp.Diagnostics.Append(req.State.Get(ctx, state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	r.modifyPlan(&plan, state)
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// session runs f in a signed-in session, which it signs out of whatever f
// does: a session left open holds one of the router's few until it expires.
func (r *singleton[M]) session(ctx context.Context, diags *diag.Diagnostics, f func(s *client.Session)) {
	if r.client == nil {
		diags.AddError("Provider not configured", "The cr1000 provider has no router to reach.")
		return
	}
	s, err := r.client.Open(ctx)
	if err != nil {
		diags.AddError("Signing in to the router", err.Error())
		return
	}
	defer func() {
		if err := s.Close(ctx); err != nil {
			diags.AddWarning("Signing out of the router",
				"The session stays open until the router expires it: "+err.Error())
		}
	}()
	f(s)
}

// write changes the router's settings from what it has to plan, and returns
// what it has afterward.
func (r *singleton[M]) write(ctx context.Context, plan, state, config *M, diags *diag.Diagnostics) (out *M) {
	r.session(ctx, diags, func(s *client.Session) {
		p, err := readPages(ctx, s, r.pages)
		if err != nil {
			diags.AddError("Reading "+r.what, err.Error())
			return
		}
		ws, err := r.writes(p, plan, state, config)
		if err != nil {
			diags.AddError("Configuring "+r.what, err.Error())
			return
		}
		for _, w := range ws {
			if err := s.Write(ctx, w); err != nil {
				diags.AddError("Configuring "+r.what, err.Error())
				return
			}
		}
		if len(ws) > 0 {
			if p, err = readPages(ctx, s, r.pages); err != nil {
				diags.AddError("Reading "+r.what+" back", err.Error())
				return
			}
		}
		if out, err = r.read(p, plan); err != nil {
			diags.AddError("Reading "+r.what+" back", err.Error())
			out = nil
			return
		}
		for _, m := range mismatches(plan, out) {
			diags.AddAttributeError(m.path, "The router didn't take a setting",
				fmt.Sprintf("After the write, the router has %s where the plan has %s.", m.got, m.want))
		}
		if diags.HasError() {
			out = nil
		}
	})
	return out
}

func (r *singleton[M]) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if out := r.write(ctx, &plan, nil, &config, &resp.Diagnostics); out != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
	}
}

func (r *singleton[M]) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state M
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.session(ctx, &resp.Diagnostics, func(s *client.Session) {
		p, err := readPages(ctx, s, r.pages)
		if err != nil {
			resp.Diagnostics.AddError("Reading "+r.what, err.Error())
			return
		}
		out, err := r.read(p, &state)
		if err != nil {
			resp.Diagnostics.AddError("Reading "+r.what, err.Error())
			return
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
	})
}

func (r *singleton[M]) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state, config M
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if out := r.write(ctx, &plan, &state, &config, &resp.Diagnostics); out != nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
	}
}

func (r *singleton[M]) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddWarning("The router keeps its settings",
		"Destroying cr1000_"+r.name+" removes it from state and changes nothing on the router.")
}

func (r *singleton[M]) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
