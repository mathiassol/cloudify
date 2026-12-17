package provider

import (
	"context"
	"net/url"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// secretResource is one secret. Its value is write-only: Terraform keeps
// what it set, Cloudify never sends values back.
type secretResource struct{ c *client }

type secretModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Scope       types.String `tfsdk:"scope"`
	Target      types.String `tfsdk:"target"`
	Value       types.String `tfsdk:"value"`
	Description types.String `tfsdk:"description"`
}

func newSecretResource() resource.Resource { return &secretResource{} }

func (r *secretResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

func (r *secretResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "A secret that pods use as an environment variable or file.",
		Attributes: map[string]schema.Attribute{
			"id":   schema.StringAttribute{Computed: true, Description: "The secret id.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, PlanModifiers: replace, Description: "The name pods refer to, e.g. STRIPE_KEY."},
			"scope": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("global"), PlanModifiers: replace,
				Description: "global, project (target: shop or shop/production) or pod (target: the pod)."},
			"target":      schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""), PlanModifiers: replace, Description: "The project (shop, or shop/production for one environment) or pod the secret belongs to; empty for global."},
			"value":       schema.StringAttribute{Required: true, Sensitive: true, Description: "The secret value. Stored encrypted in Cloudify; Terraform keeps it in its state, so protect the state file."},
			"description": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString(""), Description: "A note shown next to the secret."},
		},
	}
}

func (r *secretResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c, ok := req.ProviderData.(*client); ok {
		r.c = c
	}
}

func (r *secretResource) put(ctx context.Context, m *secretModel) error {
	var res struct {
		Secret struct {
			ID string `json:"id"`
		} `json:"secret"`
	}
	err := r.c.do(ctx, "PUT", "/secrets", map[string]string{"scope": m.Scope.ValueString(), "target": m.Target.ValueString(),
		"name": m.Name.ValueString(), "value": m.Value.ValueString(), "description": m.Description.ValueString()}, &res)
	if err == nil {
		m.ID = types.StringValue(res.Secret.ID)
	}
	return err
}

func (r *secretResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.put(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Could not save secret "+plan.Name.ValueString(), err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *secretResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var res struct {
		Secrets []struct {
			ID          string `json:"id"`
			Description string `json:"description"`
		} `json:"secrets"`
	}
	q := url.Values{"scope": {st.Scope.ValueString()}, "target": {st.Target.ValueString()}}
	if err := r.c.do(ctx, "GET", "/secrets?"+q.Encode(), nil, &res); err != nil {
		resp.Diagnostics.AddError("Could not read secrets", err.Error())
		return
	}
	for _, s := range res.Secrets {
		if s.ID == st.ID.ValueString() {
			st.Description = types.StringValue(s.Description)
			resp.Diagnostics.Append(resp.State.Set(ctx, st)...)
			return
		}
	}
	resp.State.RemoveResource(ctx)
}

func (r *secretResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan secretModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.put(ctx, &plan); err != nil {
		resp.Diagnostics.AddError("Could not save secret "+plan.Name.ValueString(), err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *secretResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st secretModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.do(ctx, "DELETE", "/secrets/"+url.PathEscape(st.ID.ValueString()), nil, nil); err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Could not delete secret "+st.Name.ValueString(), err.Error())
	}
}
