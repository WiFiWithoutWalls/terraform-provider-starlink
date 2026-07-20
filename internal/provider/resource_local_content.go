package provider

import (
	"context"
	"os"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

var (
	_ resource.Resource                = (*localContentResource)(nil)
	_ resource.ResourceWithConfigure   = (*localContentResource)(nil)
	_ resource.ResourceWithModifyPlan  = (*localContentResource)(nil)
	_ resource.ResourceWithImportState = (*localContentResource)(nil)
)

// NewLocalContentResource constructs the starlink_local_content resource.
func NewLocalContentResource() resource.Resource { return &localContentResource{} }

type localContentResource struct {
	api *client.Client
}

type localContentModel struct {
	ID              types.String `tfsdk:"id"`
	Filename        types.String `tfsdk:"filename"`
	Content         types.String `tfsdk:"content"`
	Source          types.String `tfsdk:"source"`
	ContentHash     types.String `tfsdk:"content_hash"`
	FileContentID   types.String `tfsdk:"file_content_id"`
	FileContentHash types.String `tfsdk:"file_content_hash"`
}

func (r *localContentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_local_content"
}

func (r *localContentResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A file uploaded to Starlink for routers to serve from their local HTTPS server: " +
			"in practice, the captive portal page.\n\n" +
			"This resource is **content addressed**. The hash Starlink assigns (MD5, base64) is computed " +
			"locally at plan time, so an unchanged file produces no diff and no upload. That matters because " +
			"every upload mints a new content id, and rewriting the router config to point at it pushes a " +
			"change to every router on that config. Uploading a byte-identical page would churn the whole " +
			"fleet for nothing.\n\n" +
			"Changing the content replaces the resource: the API has no way to mutate an uploaded file in place.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The `fileContentId` Starlink assigned to the upload.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"filename": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Filename to upload under. Must be at most " +
					"100 characters; longer names are rejected by the API.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"content": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Inline file content. Exactly one of `content` or `source` must be set. " +
					"Must be at most 4MB.",
			},
			"source": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Path to a file whose contents are uploaded. Exactly one of `content` " +
					"or `source` must be set. The file is read at plan time so the content hash can be " +
					"compared before anything is uploaded.",
			},
			"content_hash": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "MD5-base64 hash of the content, computed locally. This is the same " +
					"hash Starlink assigns server-side, which is what makes the no-op comparison possible.",
			},
			"file_content_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The `fileContentId` to reference from a router config's `http_server` block.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"file_content_hash": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The `fileContentHash` Starlink returned, to reference from a router config's `http_server` block.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *localContentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.api = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

// resolveContent reads the bytes this resource should upload from whichever of
// content/source is set, enforcing the exactly-one rule.
func resolveContent(model localContentModel, diags interface {
	AddError(string, string)
	AddAttributeError(path.Path, string, string)
},
) ([]byte, bool) {
	hasContent := !model.Content.IsNull() && !model.Content.IsUnknown()
	hasSource := !model.Source.IsNull() && !model.Source.IsUnknown()

	switch {
	case hasContent && hasSource:
		diags.AddError(
			"Conflicting local content source",
			"Only one of content or source may be set on starlink_local_content.",
		)
		return nil, false
	case hasContent:
		return []byte(model.Content.ValueString()), true
	case hasSource:
		data, err := os.ReadFile(model.Source.ValueString())
		if err != nil {
			diags.AddAttributeError(
				path.Root("source"),
				"Unable to read the local content source file",
				err.Error(),
			)
			return nil, false
		}
		return data, true
	default:
		// Both unknown at plan time is legitimate (the value comes from
		// another resource); the caller decides whether that is acceptable.
		if model.Content.IsUnknown() || model.Source.IsUnknown() {
			return nil, false
		}
		diags.AddError(
			"Missing local content",
			"One of content or source must be set on starlink_local_content.",
		)
		return nil, false
	}
}

// ModifyPlan computes the content hash locally and turns a change in it into a
// replacement. Doing this at plan time is the whole point of the resource: a
// practitioner sees "no changes" for an unchanged portal page instead of an
// upload plus a fleet-wide config rewrite.
func (r *localContentResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}

	var plan localContentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	content, ok := resolveContent(plan, &resp.Diagnostics)
	if !ok {
		// Either an error was recorded, or the content is not knowable yet, in
		// which case the hash stays unknown and is resolved during apply.
		return
	}

	if err := client.ValidateLocalContent(plan.Filename.ValueString(), content); err != nil {
		resp.Diagnostics.AddError("Invalid local content", err.Error())
		return
	}

	hash := client.LocalContentHash(content)
	plan.ContentHash = types.StringValue(hash)

	if !req.State.Raw.IsNull() {
		var state localContentModel
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
		if resp.Diagnostics.HasError() {
			return
		}
		if state.ContentHash.ValueString() != hash {
			// The upload is immutable, so new bytes mean a new object.
			resp.RequiresReplace = append(resp.RequiresReplace, path.Root("content_hash"))
			plan.ID = types.StringUnknown()
			plan.FileContentID = types.StringUnknown()
			plan.FileContentHash = types.StringUnknown()
		}
	}

	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

func (r *localContentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan localContentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	content, ok := resolveContent(plan, &resp.Diagnostics)
	if !ok {
		if !resp.Diagnostics.HasError() {
			resp.Diagnostics.AddError("Missing local content", "Content was still unknown at apply time.")
		}
		return
	}

	uploaded, err := r.api.UploadLocalContent(ctx, plan.Filename.ValueString(), content)
	if err != nil {
		resp.Diagnostics.AddError("Unable to upload local content", err.Error())
		return
	}

	plan.ID = types.StringValue(uploaded.FileContentID)
	plan.FileContentID = types.StringValue(uploaded.FileContentID)
	plan.FileContentHash = types.StringValue(uploaded.FileContentHash)
	plan.ContentHash = types.StringValue(client.LocalContentHash(content))

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Read is a no-op beyond keeping state. Uploaded content is immutable and the
// API exposes no per-id read, so there is nothing to refresh: the local hash
// is the source of truth for whether a change is needed.
func (r *localContentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state localContentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only ever runs for changes that do not touch the content, because a
// content change is planned as a replacement.
func (r *localContentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan localContentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete drops the resource from state. The API has no endpoint to remove
// uploaded content, so the object remains on the account; saying so is better
// than pretending a deletion happened.
func (r *localContentResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddWarning(
		"Uploaded content was not removed from Starlink",
		"The Starlink Enterprise API has no endpoint for deleting previously uploaded local content. "+
			"The resource has been removed from Terraform state, but the uploaded file remains on the "+
			"account. It is harmless once no router config references it.",
	)
}

func (r *localContentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
	resp.Diagnostics.AddWarning(
		"Imported local content has no readable contents",
		"The API cannot return the bytes of previously uploaded content, so content/source and "+
			"content_hash cannot be populated by import. Set them in configuration to match the "+
			"uploaded file, or expect the next apply to replace this resource.",
	)
}
