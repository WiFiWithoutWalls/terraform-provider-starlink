package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

var (
	_ datasource.DataSource              = (*userTerminalsDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*userTerminalsDataSource)(nil)
	_ datasource.DataSource              = (*serviceLinesDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*serviceLinesDataSource)(nil)
	_ datasource.DataSource              = (*routerConfigDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*routerConfigDataSource)(nil)
)

// ---------------------------------------------------------------------------
// starlink_user_terminals
// ---------------------------------------------------------------------------

// NewUserTerminalsDataSource constructs the starlink_user_terminals data source.
func NewUserTerminalsDataSource() datasource.DataSource { return &userTerminalsDataSource{} }

type userTerminalsDataSource struct {
	api *client.Client
}

type userTerminalsModel struct {
	UserTerminals []userTerminalModel `tfsdk:"user_terminals"`
}

type userTerminalModel struct {
	DeviceID          types.String     `tfsdk:"device_id"`
	Nickname          types.String     `tfsdk:"nickname"`
	ServiceLineNumber types.String     `tfsdk:"service_line_number"`
	Routers           []routerRefModel `tfsdk:"routers"`
}

type routerRefModel struct {
	RouterID types.String `tfsdk:"router_id"`
	Nickname types.String `tfsdk:"nickname"`
	ConfigID types.String `tfsdk:"config_id"`
}

func (d *userTerminalsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user_terminals"
}

func (d *userTerminalsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every user terminal (dish) on the account, with the routers bonded to it and " +
			"the router configuration each one is currently assigned to.\n\n" +
			"This is the practical way to discover router ids for `starlink_router_config_assignment`, and " +
			"to see which dishes are missing a captive-portal configuration.",
		Attributes: map[string]schema.Attribute{
			"user_terminals": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "All user terminals on the account.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"device_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "The `userTerminalId`, which is the identifier every other system keys off.",
						},
						"nickname": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable name, when one is set.",
						},
						"service_line_number": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Service line this terminal is attached to, when one is attached.",
						},
						"routers": schema.ListNestedAttribute{
							Computed:            true,
							MarkdownDescription: "Routers bonded to this terminal.",
							NestedObject: schema.NestedAttributeObject{
								Attributes: map[string]schema.Attribute{
									"router_id": schema.StringAttribute{
										Computed:            true,
										MarkdownDescription: "Router identifier, for use in `starlink_router_config_assignment`.",
									},
									"nickname": schema.StringAttribute{
										Computed:            true,
										MarkdownDescription: "Human-readable name, when one is set.",
									},
									"config_id": schema.StringAttribute{
										Computed: true,
										MarkdownDescription: "Router configuration currently assigned, or null when " +
											"the router has none.",
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func (d *userTerminalsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *userTerminalsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	terminals, err := d.api.ListUserTerminals(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to list user terminals", err.Error())
		return
	}

	model := userTerminalsModel{}
	for _, t := range terminals {
		terminal := userTerminalModel{
			DeviceID:          types.StringValue(t.DeviceID),
			Nickname:          stringPtrValue(t.Nickname),
			ServiceLineNumber: stringPtrValue(t.ServiceLineNumber),
		}
		for _, r := range t.Routers {
			terminal.Routers = append(terminal.Routers, routerRefModel{
				RouterID: types.StringValue(r.RouterID),
				Nickname: stringPtrValue(r.Nickname),
				ConfigID: stringPtrValue(r.ConfigID),
			})
		}
		model.UserTerminals = append(model.UserTerminals, terminal)
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// ---------------------------------------------------------------------------
// starlink_service_lines
// ---------------------------------------------------------------------------

// NewServiceLinesDataSource constructs the starlink_service_lines data source.
func NewServiceLinesDataSource() datasource.DataSource { return &serviceLinesDataSource{} }

type serviceLinesDataSource struct {
	api *client.Client
}

type serviceLinesModel struct {
	ServiceLines []serviceLineModel `tfsdk:"service_lines"`
}

type serviceLineModel struct {
	ServiceLineNumber  types.String `tfsdk:"service_line_number"`
	Nickname           types.String `tfsdk:"nickname"`
	ProductReferenceID types.String `tfsdk:"product_reference_id"`
	OptInProductID     types.String `tfsdk:"opt_in_product_id"`
	Active             types.Bool   `tfsdk:"active"`
	StartDate          types.String `tfsdk:"start_date"`
	EndDate            types.String `tfsdk:"end_date"`
}

func (d *serviceLinesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_service_lines"
}

func (d *serviceLinesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every service line on the account.",
		Attributes: map[string]schema.Attribute{
			"service_lines": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "All service lines on the account.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"service_line_number": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "The service line number.",
						},
						"nickname": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Human-readable name, when one is set.",
						},
						"product_reference_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Product the line is currently on.",
						},
						"opt_in_product_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Priority-data opt-in product, when the line has one.",
						},
						"active": schema.BoolAttribute{
							Computed:            true,
							MarkdownDescription: "Whether the line is currently active.",
						},
						"start_date": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Service start date, when set.",
						},
						"end_date": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Service end date, when set.",
						},
					},
				},
			},
		},
	}
}

func (d *serviceLinesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *serviceLinesDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	lines, err := d.api.ListServiceLines(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Unable to list service lines", err.Error())
		return
	}

	model := serviceLinesModel{}
	for _, l := range lines {
		model.ServiceLines = append(model.ServiceLines, serviceLineModel{
			ServiceLineNumber:  types.StringValue(l.ServiceLineNumber),
			Nickname:           stringPtrValue(l.Nickname),
			ProductReferenceID: types.StringValue(l.ProductReferenceID),
			OptInProductID:     stringPtrValue(l.OptInProductID),
			Active:             types.BoolValue(l.Active),
			StartDate:          stringPtrValue(l.StartDate),
			EndDate:            stringPtrValue(l.EndDate),
		})
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &model)...)
}

// ---------------------------------------------------------------------------
// starlink_router_config
// ---------------------------------------------------------------------------

// NewRouterConfigDataSource constructs the starlink_router_config data source.
func NewRouterConfigDataSource() datasource.DataSource { return &routerConfigDataSource{} }

type routerConfigDataSource struct {
	api *client.Client
}

type routerConfigDataSourceModel struct {
	ConfigID         types.String         `tfsdk:"config_id"`
	Nickname         types.String         `tfsdk:"nickname"`
	RouterConfigJSON jsontypes.Normalized `tfsdk:"router_config_json"`
}

func (d *routerConfigDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_router_config"
}

func (d *routerConfigDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads one saved router configuration by id.\n\n" +
			"The configuration body is returned as raw JSON rather than a structured object, so nothing " +
			"is lost for configs this provider does not fully model. Note that Starlink **masks secret " +
			"material on read**: the TLS private key comes back as bullet characters, not a usable key. " +
			"Never feed a value read here back into a write.",
		Attributes: map[string]schema.Attribute{
			"config_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Configuration id to read.",
			},
			"nickname": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Human-readable name of the configuration.",
			},
			"router_config_json": schema.StringAttribute{
				Computed:            true,
				CustomType:          jsontypes.NormalizedType{},
				MarkdownDescription: "The full `routerConfigJson` body, with secret material masked by the API.",
			},
		},
	}
}

func (d *routerConfigDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = clientFromProviderData(req.ProviderData, &resp.Diagnostics)
}

func (d *routerConfigDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config routerConfigDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rc, err := d.api.GetRouterConfig(ctx, config.ConfigID.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Unable to read the router config", err.Error())
		return
	}

	config.Nickname = types.StringValue(rc.Nickname)
	config.RouterConfigJSON = jsontypes.NewNormalizedValue(rc.RawJSON)

	resp.Diagnostics.Append(resp.State.Set(ctx, &config)...)
}

// stringPtrValue turns an optional API string into a Terraform value, keeping
// "absent" distinct from "empty".
func stringPtrValue(p *string) types.String {
	if p == nil {
		return types.StringNull()
	}
	return types.StringValue(*p)
}
