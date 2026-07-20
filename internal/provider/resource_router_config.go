package provider

import (
	"context"
	"encoding/json"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

var (
	_ resource.Resource                = (*routerConfigResource)(nil)
	_ resource.ResourceWithConfigure   = (*routerConfigResource)(nil)
	_ resource.ResourceWithImportState = (*routerConfigResource)(nil)
)

// NewRouterConfigResource constructs the starlink_router_config resource.
func NewRouterConfigResource() resource.Resource { return &routerConfigResource{} }

type routerConfigResource struct {
	api *client.Client
}

// ---------------------------------------------------------------------------
// Model
// ---------------------------------------------------------------------------

type routerConfigModel struct {
	ID                   types.String         `tfsdk:"id"`
	ConfigID             types.String         `tfsdk:"config_id"`
	Nickname             types.String         `tfsdk:"nickname"`
	Networks             []networkModel       `tfsdk:"network"`
	HTTPServer           *httpServerModel     `tfsdk:"http_server"`
	AdditionalConfigJSON jsontypes.Normalized `tfsdk:"additional_config_json"`
}

type networkModel struct {
	Landing                types.String          `tfsdk:"landing"`
	SandboxEnabled         types.Bool            `tfsdk:"sandbox_enabled"`
	SandboxID              types.Int64           `tfsdk:"sandbox_id"`
	SandboxDomainAllowList []types.String        `tfsdk:"sandbox_domain_allow_list"`
	BasicServiceSets       []bssModel            `tfsdk:"basic_service_set"`
	DNSStaticEntries       []dnsStaticEntryModel `tfsdk:"dns_static_entry"`
}

type bssModel struct {
	SSID     types.String `tfsdk:"ssid"`
	Band     types.String `tfsdk:"band"`
	AuthOpen types.Bool   `tfsdk:"auth_open"`
}

type dnsStaticEntryModel struct {
	Domains   []types.String `tfsdk:"domains"`
	Addresses []types.String `tfsdk:"addresses"`
}

type httpServerModel struct {
	DomainName                types.String   `tfsdk:"domain_name"`
	TLSCert                   types.String   `tfsdk:"tls_cert"`
	TLSKey                    types.String   `tfsdk:"tls_key"`
	FileContentID             types.String   `tfsdk:"file_content_id"`
	FileContentHash           types.String   `tfsdk:"file_content_hash"`
	AccessControlAllowOrigins []types.String `tfsdk:"access_control_allow_origins"`
}

// ---------------------------------------------------------------------------
// Schema
// ---------------------------------------------------------------------------

func (r *routerConfigResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_router_config"
}

func (r *routerConfigResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A saved Starlink router configuration: the wireless networks a router " +
			"broadcasts, whether clients are sandboxed behind a captive portal, and the portal the " +
			"router's local HTTPS server serves.\n\n" +
			"Creating this resource only *saves* a configuration. Nothing reaches a router until a " +
			"`starlink_router_config_assignment` points routers at it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The config id Starlink assigned.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"config_id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The config id Starlink assigned. Reference this from `starlink_router_config_assignment`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"nickname": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Human-readable name for the configuration, as shown in the Starlink console.",
			},
			"additional_config_json": schema.StringAttribute{
				Optional:   true,
				Computed:   true,
				CustomType: jsontypes.NormalizedType{},
				MarkdownDescription: "Top-level `routerConfigJson` keys this provider does not model, as a " +
					"JSON object. This is where the large family of `apply*` flags lives " +
					"(`applyNetworks`, `applyHttpServer`, `applySetupComplete`, and so on), along with " +
					"`setupComplete` and anything Starlink adds later.\n\n" +
					"These keys are merged into the configuration body verbatim. Comparison is semantic, " +
					"so key order and whitespace do not produce spurious diffs. Leaving this unset adopts " +
					"whatever the live configuration already carries, which is what makes importing an " +
					"existing config safe.",
			},
		},
		Blocks: map[string]schema.Block{
			"network": schema.ListNestedBlock{
				MarkdownDescription: "A wireless network the router broadcasts. Sandboxing is a per-network " +
					"property.\n\n" +
					"A `network` block is authoritative: applying replaces the live network list entirely.",
				NestedObject: schema.NestedBlockObject{
					Attributes: map[string]schema.Attribute{
						"landing": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "URL sandboxed clients are sent to, i.e. the captive portal.",
						},
						"sandbox_enabled": schema.BoolAttribute{
							Optional: true,
							MarkdownDescription: "Whether clients on this network start sandboxed. A sandboxed " +
								"client can reach only the hosts in `sandbox_domain_allow_list` until it is " +
								"explicitly released at runtime.",
						},
						"sandbox_id": schema.Int64Attribute{
							Optional:            true,
							MarkdownDescription: "Sandbox identifier this network's clients are placed in.",
						},
						"sandbox_domain_allow_list": schema.ListAttribute{
							Optional:    true,
							ElementType: types.StringType,
							MarkdownDescription: "Hosts a sandboxed client may always reach. In practice: the " +
								"portal's own backend, the payment processor, and any messaging service that " +
								"should keep working before a client is released.",
						},
					},
					Blocks: map[string]schema.Block{
						"basic_service_set": schema.ListNestedBlock{
							MarkdownDescription: "One SSID on one radio band.",
							NestedObject: schema.NestedBlockObject{
								Attributes: map[string]schema.Attribute{
									"ssid": schema.StringAttribute{
										Required:            true,
										MarkdownDescription: "The broadcast network name.",
									},
									"band": schema.StringAttribute{
										Required: true,
										MarkdownDescription: "Radio band. Known values: `RF_2GHZ`, `RF_5GHZ`, " +
											"`RF_5GHZ_HIGH`. Not validated against a fixed list, because the " +
											"full enum is not documented and rejecting a valid band would be " +
											"worse than passing it through.",
									},
									"auth_open": schema.BoolAttribute{
										Optional: true,
										Computed: true,
										Default:  booldefault.StaticBool(true),
										MarkdownDescription: "Broadcast this SSID with open authentication " +
											"(no passphrase). Defaults to `true`, which is the shape verified " +
											"against the live API; with sandboxing on, the captive portal is " +
											"the gate rather than a WPA key.",
									},
								},
							},
						},
						"dns_static_entry": schema.ListNestedBlock{
							MarkdownDescription: "Pin domains to fixed addresses at the router. Pointing the OS " +
								"captive-portal probe hosts at the router is what makes the portal sheet pop " +
								"automatically when a device joins.",
							NestedObject: schema.NestedBlockObject{
								Attributes: map[string]schema.Attribute{
									"domains": schema.ListAttribute{
										Required:            true,
										ElementType:         types.StringType,
										MarkdownDescription: "Domains to answer locally.",
									},
									"addresses": schema.ListAttribute{
										Required:            true,
										ElementType:         types.StringType,
										MarkdownDescription: "Addresses to answer with, typically the router's own LAN address.",
									},
								},
							},
						},
					},
				},
			},
			"http_server": schema.SingleNestedBlock{
				MarkdownDescription: "The router's local HTTPS server: the captive portal itself.",
				Attributes: map[string]schema.Attribute{
					"domain_name": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Domain the local HTTPS server presents, matching the TLS certificate.",
					},
					"tls_cert": schema.StringAttribute{
						Optional:  true,
						Sensitive: true,
						MarkdownDescription: "TLS certificate in **PEM** form, typically the full chain. Pass " +
							"`acme_certificate.example.certificate_pem` directly; the base64 encoding the API " +
							"expects is applied internally, so nothing needs pre-encoding.\n\n" +
							"Comparison is semantic: a certificate that differs only in line wrapping or a " +
							"trailing newline does not plan as a change. That matters because rewriting a " +
							"router config pushes to every router using it.",
					},
					"tls_key": schema.StringAttribute{
						Optional:  true,
						Sensitive: true,
						MarkdownDescription: "TLS private key in **PEM** form, e.g. " +
							"`acme_certificate.example.private_key_pem`. Base64 encoding is applied internally.\n\n" +
							"**This attribute is effectively write-only.** Reading a router config back returns " +
							"the key as ten bullet characters (`••••••••••`), never the real key. The provider " +
							"therefore never populates this from a read, and refuses to write a masked value: " +
							"doing so would replace the working key with literal bullet characters on every " +
							"router serving this config. Omit it to leave the key Starlink already holds in " +
							"place and rotate the certificate alone.",
					},
					"file_content_id": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "`fileContentId` of the page to serve, from `starlink_local_content`.",
					},
					"file_content_hash": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "`fileContentHash` of the page to serve, from `starlink_local_content`.",
					},
					"access_control_allow_origins": schema.ListAttribute{
						Optional:            true,
						ElementType:         types.StringType,
						MarkdownDescription: "Origins the portal page may call, as CORS allow-origins.",
					},
				},
			},
		},
	}
}

func (r *routerConfigResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.api = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

// ---------------------------------------------------------------------------
// Model <-> API document
// ---------------------------------------------------------------------------

func stringSlice(in []types.String) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v.IsNull() || v.IsUnknown() {
			continue
		}
		out = append(out, v.ValueString())
	}
	return out
}

func toStringSlice(in []string) []types.String {
	if len(in) == 0 {
		return nil
	}
	out := make([]types.String, 0, len(in))
	for _, v := range in {
		out = append(out, types.StringValue(v))
	}
	return out
}

func boolPtr(v types.Bool) *bool {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	b := v.ValueBool()
	return &b
}

func int64Ptr(v types.Int64) *int64 {
	if v.IsNull() || v.IsUnknown() {
		return nil
	}
	i := v.ValueInt64()
	return &i
}

func boolValue(p *bool) types.Bool {
	if p == nil {
		return types.BoolNull()
	}
	return types.BoolValue(*p)
}

func int64Value(p *int64) types.Int64 {
	if p == nil {
		return types.Int64Null()
	}
	return types.Int64Value(*p)
}

func stringValueOrNull(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

// toDocument converts the Terraform model into the API's routerConfigJson
// document.
func toDocument(model routerConfigModel, diags *diag.Diagnostics) (client.RouterConfigDocument, bool) {
	doc := client.RouterConfigDocument{}

	for _, n := range model.Networks {
		network := client.Network{
			Landing:                n.Landing.ValueString(),
			SandboxEnabled:         boolPtr(n.SandboxEnabled),
			SandboxID:              int64Ptr(n.SandboxID),
			SandboxDomainAllowList: stringSlice(n.SandboxDomainAllowList),
		}
		for _, b := range n.BasicServiceSets {
			bss := client.BasicServiceSet{
				SSID: b.SSID.ValueString(),
				Band: b.Band.ValueString(),
			}
			// Only the open-auth shape is verified against the live API, and
			// it is an empty object rather than a boolean.
			if b.AuthOpen.IsNull() || b.AuthOpen.ValueBool() {
				bss.AuthOpen = &struct{}{}
			}
			network.BasicServiceSets = append(network.BasicServiceSets, bss)
		}
		for _, d := range n.DNSStaticEntries {
			network.DNSStaticEntries = append(network.DNSStaticEntries, client.DNSStaticEntry{
				Domains:   stringSlice(d.Domains),
				Addresses: stringSlice(d.Addresses),
			})
		}
		doc.Networks = append(doc.Networks, network)
	}

	if hs := model.HTTPServer; hs != nil {
		httpServer := &client.HTTPServer{
			DomainName:                hs.DomainName.ValueString(),
			FileContentID:             hs.FileContentID.ValueString(),
			FileContentHash:           hs.FileContentHash.ValueString(),
			AccessControlAllowOrigins: stringSlice(hs.AccessControlAllowOrigins),
		}
		// Certificate and key travel in the SAME config body as domain_name, so
		// a hostname rename moves the certificate with it in one PUT. Splitting
		// them across two calls would open a window where the router serves the
		// new hostname with the old certificate.
		tls := &client.TLS{}
		var haveTLS bool

		if cert := hs.TLSCert.ValueString(); cert != "" {
			encoded, err := client.EncodePEM(cert)
			if err != nil {
				diags.AddAttributeError(
					path.Root("http_server").AtName("tls_cert"),
					"Invalid TLS certificate", err.Error(),
				)
				return doc, false
			}
			tls.Cert = encoded
			haveTLS = true
		}

		if key := hs.TLSKey.ValueString(); key != "" {
			// The masked read-back is the live footgun: ten bullet characters
			// where the key should be. Writing that back destroys the key on
			// every router using this config.
			if client.IsMasked(key) {
				diags.AddAttributeError(
					path.Root("http_server").AtName("tls_key"),
					"Refusing to write a masked TLS private key",
					"The configured tls_key is Starlink's secret mask ("+client.DescribeMask(key)+"), not a "+
						"real key. This happens when a value is copied out of a config read-back or the "+
						"starlink_router_config data source, which never return the real key. Supply the real "+
						"PEM private key, or omit tls_key entirely to keep the key Starlink already holds.",
				)
				return doc, false
			}
			encoded, err := client.EncodePEM(key)
			if err != nil {
				diags.AddAttributeError(
					path.Root("http_server").AtName("tls_key"),
					"Invalid TLS private key", err.Error(),
				)
				return doc, false
			}
			tls.Key = encoded
			haveTLS = true
		}

		if haveTLS {
			httpServer.TLS = tls
		}
		doc.HTTPServer = httpServer
	}

	if !model.AdditionalConfigJSON.IsNull() && !model.AdditionalConfigJSON.IsUnknown() {
		var extra map[string]json.RawMessage
		if err := json.Unmarshal([]byte(model.AdditionalConfigJSON.ValueString()), &extra); err != nil {
			diags.AddAttributeError(
				path.Root("additional_config_json"),
				"Invalid additional_config_json",
				"additional_config_json must be a JSON object: "+err.Error(),
			)
			return doc, false
		}
		doc.Additional = extra
	}

	return doc, true
}

// fromDocument converts an API document back into the Terraform model.
//
// prior carries the last known state, which is what makes the masked TLS
// read-back survivable: when the API hands back a mask instead of the real
// certificate, the previously configured value is kept rather than writing the
// mask into state and planning a destructive change on the next apply.
func fromDocument(rc *client.RouterConfig, prior *routerConfigModel, diags *diag.Diagnostics) routerConfigModel {
	model := routerConfigModel{
		ID:       types.StringValue(rc.ConfigID),
		ConfigID: types.StringValue(rc.ConfigID),
		Nickname: types.StringValue(rc.Nickname),
	}

	for _, n := range rc.Document.Networks {
		network := networkModel{
			Landing:                stringValueOrNull(n.Landing),
			SandboxEnabled:         boolValue(n.SandboxEnabled),
			SandboxID:              int64Value(n.SandboxID),
			SandboxDomainAllowList: toStringSlice(n.SandboxDomainAllowList),
		}
		for _, b := range n.BasicServiceSets {
			network.BasicServiceSets = append(network.BasicServiceSets, bssModel{
				SSID:     types.StringValue(b.SSID),
				Band:     types.StringValue(b.Band),
				AuthOpen: types.BoolValue(b.AuthOpen != nil),
			})
		}
		for _, d := range n.DNSStaticEntries {
			network.DNSStaticEntries = append(network.DNSStaticEntries, dnsStaticEntryModel{
				Domains:   toStringSlice(d.Domains),
				Addresses: toStringSlice(d.Addresses),
			})
		}
		model.Networks = append(model.Networks, network)
	}

	if hs := rc.Document.HTTPServer; hs != nil {
		httpServer := &httpServerModel{
			DomainName:                stringValueOrNull(hs.DomainName),
			FileContentID:             stringValueOrNull(hs.FileContentID),
			FileContentHash:           stringValueOrNull(hs.FileContentHash),
			AccessControlAllowOrigins: toStringSlice(hs.AccessControlAllowOrigins),
		}
		httpServer.TLSCert = certFromReadBack(hs, prior)
		httpServer.TLSKey = keyFromReadBack(prior)
		model.HTTPServer = httpServer
	}

	model.AdditionalConfigJSON = additionalFromDocument(rc.Document, diags)
	return model
}

// certFromReadBack decides what to store for the TLS certificate after a read.
//
// The API returns the certificate for real (base64 PEM), so genuine drift, a
// certificate rotated outside Terraform, must be recorded. But it comes back
// re-encoded, so a byte comparison against the configured PEM would report a
// change on every plan. Comparing the decoded PEM blocks instead keeps the
// practitioner's own formatting in state whenever the material is the same.
func certFromReadBack(hs *client.HTTPServer, prior *routerConfigModel) types.String {
	priorCert := types.StringNull()
	if prior != nil && prior.HTTPServer != nil {
		priorCert = prior.HTTPServer.TLSCert
	}

	// Nothing usable came back: keep whatever was configured rather than
	// blanking it.
	if hs.TLS == nil || hs.TLS.Cert == "" || client.IsMasked(hs.TLS.Cert) {
		return priorCert
	}

	decoded, err := client.DecodePEM(hs.TLS.Cert)
	if err != nil || decoded == "" {
		return priorCert
	}
	// Same certificate, different formatting: keep the configured text so the
	// plan stays empty.
	if !priorCert.IsNull() && client.PEMEqual(priorCert.ValueString(), decoded) {
		return priorCert
	}
	return types.StringValue(decoded)
}

// keyFromReadBack always returns the prior value, never anything from the API.
//
// The private key is write-only: the live API returns it as ten bullet
// characters and never as real material (verified against the live account).
// There is consequently nothing a read can tell us about the key, so the
// configured value is authoritative. Populating state from the read-back would
// both lose the real key and plan to write bullet characters to the fleet on
// the next apply.
func keyFromReadBack(prior *routerConfigModel) types.String {
	if prior != nil && prior.HTTPServer != nil {
		return prior.HTTPServer.TLSKey
	}
	return types.StringNull()
}

// additionalFromDocument renders the unmodelled top-level keys as normalized
// JSON, or null when there are none.
func additionalFromDocument(doc client.RouterConfigDocument, diags *diag.Diagnostics) jsontypes.Normalized {
	if len(doc.Additional) == 0 {
		return jsontypes.NewNormalizedNull()
	}
	encoded, err := json.Marshal(doc.Additional)
	if err != nil {
		diags.AddError("Unable to encode additional router config keys", err.Error())
		return jsontypes.NewNormalizedNull()
	}
	return jsontypes.NewNormalizedValue(string(encoded))
}

// ---------------------------------------------------------------------------
// CRUD
// ---------------------------------------------------------------------------

func (r *routerConfigResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan routerConfigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	doc, ok := toDocument(plan, &resp.Diagnostics)
	if !ok {
		return
	}

	created, err := r.api.CreateRouterConfig(ctx, plan.Nickname.ValueString(), doc)
	if err != nil {
		resp.Diagnostics.AddError("Unable to create the router config", err.Error())
		return
	}

	// Keep the practitioner's own values, filling in only what the API
	// assigned. Re-deriving everything from the create response would swap the
	// real certificate for whatever the API chose to echo back.
	plan.ID = types.StringValue(created.ConfigID)
	plan.ConfigID = types.StringValue(created.ConfigID)
	if plan.AdditionalConfigJSON.IsUnknown() {
		plan.AdditionalConfigJSON = additionalFromDocument(doc, &resp.Diagnostics)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *routerConfigResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state routerConfigModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rc, err := r.api.GetRouterConfig(ctx, state.ID.ValueString())
	if err != nil {
		if client.StatusOf(err) == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read the router config", err.Error())
		return
	}

	refreshed := fromDocument(rc, &state, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &refreshed)...)
}

func (r *routerConfigResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan routerConfigModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state routerConfigModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	doc, ok := toDocument(plan, &resp.Diagnostics)
	if !ok {
		return
	}

	configID := state.ID.ValueString()
	if _, err := r.api.UpdateRouterConfig(ctx, configID, plan.Nickname.ValueString(), doc); err != nil {
		resp.Diagnostics.AddError("Unable to update the router config", err.Error())
		return
	}

	plan.ID = types.StringValue(configID)
	plan.ConfigID = types.StringValue(configID)
	if plan.AdditionalConfigJSON.IsUnknown() {
		plan.AdditionalConfigJSON = additionalFromDocument(doc, &resp.Diagnostics)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// Delete removes the resource from state. The Starlink Enterprise API exposes
// no endpoint for deleting a saved router config, so the configuration itself
// remains on the account.
func (r *routerConfigResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddWarning(
		"Router config was not deleted from Starlink",
		"The Starlink Enterprise API has no endpoint for deleting a saved router configuration. "+
			"The resource has been removed from Terraform state, but the configuration still exists on "+
			"the account and any router still assigned to it keeps using it. Reassign those routers with "+
			"starlink_router_config_assignment before destroying this resource, or delete the "+
			"configuration by hand in the Starlink console.",
	)
}

func (r *routerConfigResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
