// SPDX-License-Identifier: MPL-2.0

// Package provider is the CR1000 provider: the configuration of a Verizon
// CR1000A or CR1000B router, through the API its web interface uses.
package provider

import (
	"context"
	"os"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// newClient makes the client of a router; tests replace it to reach a fake
// router.
var newClient = func(url, password string) *client.Client {
	return &client.Client{URL: url, Password: password}
}

// Address is the provider's address, under which the mirror at
// https://opentofu.regulad.xyz/ serves it.
const Address = "registry.opentofu.org/regulad/cr1000"

// DefaultURL is the router's address on its LAN as it leaves the factory, as
// verizon-router-client's RouterSettings defaults to it.
const DefaultURL = "https://192.168.1.1"

// Environment variables the provider falls back to.
const (
	EnvURL      = "CR1000_URL"
	EnvPassword = "CR1000_PASSWORD"
)

var _ provider.Provider = &CR1000Provider{}

// CR1000Provider is the provider.
type CR1000Provider struct {
	version string
}

type providerModel struct {
	URL      types.String `tfsdk:"url"`
	Password types.String `tfsdk:"password"`
}

// New returns the provider for version.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &CR1000Provider{version: version}
	}
}

func (p *CR1000Provider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "cr1000"
	resp.Version = p.version
}

func (p *CR1000Provider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages the configuration of a Verizon CR1000A or CR1000B Fios router, through the API its web interface uses.",
		Attributes: map[string]schema.Attribute{
			"url": schema.StringAttribute{
				MarkdownDescription: "The router's web interface, as an HTTPS URL. Defaults to `" + DefaultURL + "`, or `" + EnvURL + "`.",
				Optional:            true,
			},
			"password": schema.StringAttribute{
				MarkdownDescription: "The router's administrator password, the one its web interface signs in with. Falls back to `" + EnvPassword + "`.",
				Optional:            true,
				Sensitive:           true,
			},
		},
	}
}

func (p *CR1000Provider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var config providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if config.URL.IsUnknown() || config.Password.IsUnknown() {
		return // Known at apply; the resources read nothing until then.
	}
	u := config.URL.ValueString()
	if u == "" {
		u = os.Getenv(EnvURL)
	}
	if u == "" {
		u = DefaultURL
	}
	if !strings.HasPrefix(u, "https://") {
		resp.Diagnostics.AddAttributeError(path.Root("url"), "Invalid URL",
			"The router's web interface is reached over HTTPS: give url as https://<address>.")
		return
	}
	password := config.Password.ValueString()
	if password == "" {
		password = os.Getenv(EnvPassword)
	}
	if password == "" {
		resp.Diagnostics.AddError("Missing password",
			"Set password or "+EnvPassword+" to the router's administrator password.")
		return
	}
	c := newClient(u, password)
	resp.ResourceData = c
	resp.DataSourceData = c
}

func (p *CR1000Provider) Resources(_ context.Context) []func() resource.Resource {
	return allResources()
}

func (p *CR1000Provider) DataSources(_ context.Context) []func() datasource.DataSource {
	return nil
}
