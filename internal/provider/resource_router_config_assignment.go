package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

var (
	_ resource.Resource              = (*routerConfigAssignmentResource)(nil)
	_ resource.ResourceWithConfigure = (*routerConfigAssignmentResource)(nil)
)

// NewRouterConfigAssignmentResource constructs the
// starlink_router_config_assignment resource.
func NewRouterConfigAssignmentResource() resource.Resource {
	return &routerConfigAssignmentResource{}
}

type routerConfigAssignmentResource struct {
	api *client.Client
}

type assignmentModel struct {
	ID        types.String   `tfsdk:"id"`
	ConfigID  types.String   `tfsdk:"config_id"`
	RouterIDs []types.String `tfsdk:"router_ids"`
}

func (r *routerConfigAssignmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_router_config_assignment"
}

func (r *routerConfigAssignmentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Assigns a saved router configuration to a set of routers. This is what actually " +
			"pushes a configuration to hardware.\n\n" +
			"The API applies an assignment **all or nothing**: if the call fails, every router keeps its " +
			"previous configuration rather than a subset being updated. Online routers pick the change up " +
			"within a minute or two; offline routers have it queued until they next check in.\n\n" +
			"Destroying this resource unassigns the listed routers, which leaves them with no " +
			"configuration at all. On a fleet that relies on sandboxing to hold clients behind a captive " +
			"portal, that is a meaningful change: plan destroys deliberately.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Identifier for this assignment, equal to `config_id`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"config_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Configuration to assign, from `starlink_router_config`. Changing this " +
					"reassigns the same routers rather than recreating the resource.",
			},
			"router_ids": schema.ListAttribute{
				Required:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Routers to assign the configuration to. Router ids come from the " +
					"`starlink_user_terminals` data source.",
			},
		},
	}
}

func (r *routerConfigAssignmentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.api = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (r *routerConfigAssignmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan assignmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.api.AssignRouterConfig(ctx, plan.ConfigID.ValueString(), stringSlice(plan.RouterIDs))
	if err != nil {
		resp.Diagnostics.AddError("Unable to assign the router config", err.Error())
		return
	}

	plan.ID = plan.ConfigID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read reconciles state against the fleet: a router that no longer carries
// this configuration is dropped from router_ids, so a reassignment made
// outside Terraform shows up as a diff instead of being silently ignored.
func (r *routerConfigAssignmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state assignmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	terminals, err := r.api.ListUserTerminals(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read the fleet to verify config assignment", err.Error())
		return
	}

	assigned := map[string]bool{}
	for _, terminal := range terminals {
		for _, router := range terminal.Routers {
			if router.ConfigID != nil && *router.ConfigID == state.ConfigID.ValueString() {
				assigned[router.RouterID] = true
			}
		}
	}

	var stillAssigned []types.String
	for _, id := range state.RouterIDs {
		if assigned[id.ValueString()] {
			stillAssigned = append(stillAssigned, id)
		}
	}

	// Every managed router drifted away: the assignment no longer exists in
	// any meaningful sense, so let Terraform plan a fresh create.
	if len(stillAssigned) == 0 && len(state.RouterIDs) > 0 {
		resp.State.RemoveResource(ctx)
		return
	}

	state.RouterIDs = stillAssigned
	state.ID = state.ConfigID
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update reassigns. Routers dropped from router_ids are explicitly unassigned
// first, otherwise they would quietly keep serving the old configuration
// forever while Terraform reported success.
func (r *routerConfigAssignmentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state assignmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	planned := map[string]bool{}
	for _, id := range plan.RouterIDs {
		planned[id.ValueString()] = true
	}
	var removed []string
	for _, id := range state.RouterIDs {
		if !planned[id.ValueString()] {
			removed = append(removed, id.ValueString())
		}
	}

	if len(removed) > 0 {
		if err := r.api.AssignRouterConfig(ctx, "", removed); err != nil {
			resp.Diagnostics.AddError("Unable to unassign routers dropped from the assignment", err.Error())
			return
		}
	}

	if err := r.api.AssignRouterConfig(ctx, plan.ConfigID.ValueString(), stringSlice(plan.RouterIDs)); err != nil {
		resp.Diagnostics.AddError("Unable to assign the router config", err.Error())
		return
	}

	plan.ID = plan.ConfigID
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *routerConfigAssignmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state assignmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.api.AssignRouterConfig(ctx, "", stringSlice(state.RouterIDs)); err != nil {
		resp.Diagnostics.AddError("Unable to unassign the router config", err.Error())
		return
	}

	resp.Diagnostics.AddWarning(
		"Routers were left with no configuration",
		"The listed routers have been unassigned and now carry no router configuration. If they were "+
			"relying on this configuration for sandboxing, clients on those routers are no longer held "+
			"behind the captive portal. Assign a replacement configuration if that is not what you want.",
	)
}
