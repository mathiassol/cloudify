// Package provider implements the Cloudify Terraform provider.
package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type cloudifyProvider struct{ version string }

type providerModel struct {
	URL   types.String `tfsdk:"url"`
	Token types.String `tfsdk:"token"`
}

// New returns the provider factory.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &cloudifyProvider{version: version} }
}

func (p *cloudifyProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "cloudify"
	resp.Version = p.version
}

func (p *cloudifyProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manage Cloudify projects (pods, endpoints, variables) and secrets.",
		Attributes: map[string]schema.Attribute{
			"url": schema.StringAttribute{
				Optional:    true,
				Description: "The console address, e.g. https://console.example.dev. Default: the CLOUDIFY_URL environment variable.",
			},
			"token": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "An access token (cloudify tokens create, or Account → Access tokens). Default: CLOUDIFY_TOKEN.",
			},
		},
	}
}

func (p *cloudifyProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	url, token := os.Getenv("CLOUDIFY_URL"), os.Getenv("CLOUDIFY_TOKEN")
	if !cfg.URL.IsNull() && !cfg.URL.IsUnknown() {
		url = cfg.URL.ValueString()
	}
	if !cfg.Token.IsNull() && !cfg.Token.IsUnknown() {
		token = cfg.Token.ValueString()
	}
	if url == "" {
		resp.Diagnostics.AddAttributeError(path.Root("url"), "Missing Cloudify address", "Set url in the provider block or CLOUDIFY_URL.")
	}
	if token == "" {
		resp.Diagnostics.AddAttributeError(path.Root("token"), "Missing access token", "Set token in the provider block or CLOUDIFY_TOKEN.")
	}
	if resp.Diagnostics.HasError() {
		return
	}
	c := newClient(url, token)
	resp.ResourceData, resp.DataSourceData = c, c
}

func (p *cloudifyProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{newProjectResource, newSecretResource}
}

func (p *cloudifyProvider) DataSources(context.Context) []func() datasource.DataSource {
	return nil
}
