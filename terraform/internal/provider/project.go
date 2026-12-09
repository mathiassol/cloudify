package provider

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"gopkg.in/yaml.v3"
)

// projectResource is a whole project from a project file (the format of
// `cloudify projects export` and `cloudify apply`).
type projectResource struct{ c *client }

type projectModel struct {
	ID           types.String `tfsdk:"id"`
	Config       types.String `tfsdk:"config"`
	Prune        types.Bool   `tfsdk:"prune"`
	AllowDestroy types.Bool   `tfsdk:"allow_destroy"`
}

type applyResult struct {
	Changes []struct {
		Action string `json:"action"`
		Kind   string `json:"kind"`
		Name   string `json:"name"`
	} `json:"changes"`
	Warnings []string `json:"warnings"`
}

func newProjectResource() resource.Resource { return &projectResource{} }

func (r *projectResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_project"
}

func (r *projectResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A Cloudify project: its environments, shared variables, pods and endpoints, from a project file.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "The project id (the file's project field).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"config": schema.StringAttribute{
				Required:    true,
				Description: "The project file, YAML or JSON: file(\"shop.cloudify.yaml\") or yamlencode({...}). Secret values do not go here; use cloudify_secret.",
			},
			"prune": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Delete the project's pods and endpoints the file leaves out (with their volumes).",
			},
			"allow_destroy": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				Description: "Let terraform destroy delete the project, its pods and their data. Off by default.",
			},
		},
	}
}

func (r *projectResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if c, ok := req.ProviderData.(*client); ok {
		r.c = c
	}
}

// projectOf reads the project id from a project file.
func projectOf(config string) (string, error) {
	var f struct {
		Project string `yaml:"project"`
	}
	if err := yaml.Unmarshal([]byte(config), &f); err != nil {
		return "", fmt.Errorf("config is not valid YAML or JSON: %w", err)
	}
	if f.Project == "" {
		return "", fmt.Errorf("config has no project field")
	}
	return strings.ToLower(strings.TrimSpace(f.Project)), nil
}

func (r *projectResource) apply(ctx context.Context, m projectModel, dryRun bool) (applyResult, error) {
	q := url.Values{}
	if m.Prune.ValueBool() {
		q.Set("prune", "1")
	}
	if dryRun {
		q.Set("dryRun", "1")
	}
	var res applyResult
	err := r.c.do(ctx, "POST", "/config/apply?"+q.Encode(), []byte(m.Config.ValueString()), &res)
	return res, err
}

func (r *projectResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := projectOf(plan.Config.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("config"), "Invalid project file", err.Error())
		return
	}
	res, err := r.apply(ctx, plan, false)
	if err != nil {
		resp.Diagnostics.AddError("Could not apply the project file", err.Error())
		return
	}
	for _, w := range res.Warnings {
		resp.Diagnostics.AddWarning("Project "+id, w)
	}
	plan.ID = types.StringValue(id)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

// Read reports drift: when the project no longer matches the file, the
// state takes the project as it is now, so the plan shows the difference.
func (r *projectResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var st projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var current []byte
	if err := r.c.do(ctx, "GET", "/config/projects/"+url.PathEscape(st.ID.ValueString()), nil, &current); err != nil {
		if isNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Could not read project "+st.ID.ValueString(), err.Error())
		return
	}
	if st.Config.IsNull() || st.Config.ValueString() == "" {
		st.Config = types.StringValue(string(current)) // after import
	} else if res, err := r.apply(ctx, st, true); err != nil {
		resp.Diagnostics.AddError("Could not compare project "+st.ID.ValueString(), err.Error())
		return
	} else if len(res.Changes) > 0 {
		st.Config = types.StringValue(string(current))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, st)...)
}

func (r *projectResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior projectModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id, err := projectOf(plan.Config.ValueString())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("config"), "Invalid project file", err.Error())
		return
	}
	if id != prior.ID.ValueString() {
		resp.Diagnostics.AddAttributeError(path.Root("config"), "Project cannot be renamed",
			fmt.Sprintf("the file names project %q, but this resource manages %q; use a new resource", id, prior.ID.ValueString()))
		return
	}
	res, err := r.apply(ctx, plan, false)
	if err != nil {
		resp.Diagnostics.AddError("Could not apply the project file", err.Error())
		return
	}
	for _, w := range res.Warnings {
		resp.Diagnostics.AddWarning("Project "+id, w)
	}
	plan.ID = prior.ID
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *projectResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var st projectModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !st.AllowDestroy.ValueBool() {
		resp.Diagnostics.AddError("Destroying a project is switched off",
			fmt.Sprintf("Deleting project %s deletes its pods and their data. Set allow_destroy = true and apply first, or remove the resource from the state (terraform state rm) to keep the project.", st.ID.ValueString()))
		return
	}
	err := r.c.do(ctx, "DELETE", "/projects/"+url.PathEscape(st.ID.ValueString())+"?pods=delete", nil, nil)
	if err != nil && !isNotFound(err) {
		resp.Diagnostics.AddError("Could not delete project "+st.ID.ValueString(), err.Error())
	}
}

func (r *projectResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
