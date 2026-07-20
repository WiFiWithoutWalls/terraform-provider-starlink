// Package provider implements the Terraform provider for the Starlink
// Enterprise v2 API.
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

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

// Environment variables every provider setting falls back to, so CI can
// authenticate without any credential appearing in HCL or state.
const (
	envClientID     = "STARLINK_CLIENT_ID"
	envClientSecret = "STARLINK_CLIENT_SECRET"
	envBaseURL      = "STARLINK_API_BASE_URL"
	envTokenURL     = "STARLINK_TOKEN_URL"
	envTelemetryURL = "STARLINK_TELEMETRY_URL"
)

var (
	_ provider.Provider = (*starlinkProvider)(nil)
)

type starlinkProvider struct {
	version string
}

// New returns the provider constructor the plugin server needs.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &starlinkProvider{version: version}
	}
}

func (p *starlinkProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "starlink"
	resp.Version = p.version
}

func (p *starlinkProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manage a Starlink Enterprise fleet declaratively: router configurations, " +
			"their assignment to routers, and the captive-portal content those routers serve.",
		Attributes: map[string]schema.Attribute{
			"client_id": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Starlink Enterprise API client id. " +
					"Falls back to the `" + envClientID + "` environment variable.",
			},
			"client_secret": schema.StringAttribute{
				Optional:  true,
				Sensitive: true,
				MarkdownDescription: "Starlink Enterprise API client secret. " +
					"Falls back to the `" + envClientSecret + "` environment variable. " +
					"Prefer the environment variable so the secret never lands in HCL or state.",
			},
			"base_url": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Management API base URL. Defaults to `" + client.DefaultBaseURL + "`. " +
					"Falls back to the `" + envBaseURL + "` environment variable.",
			},
			"token_url": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "OAuth2 token endpoint. Defaults to `" + client.DefaultTokenURL + "`. " +
					"Note this is a *different host* from the management API. " +
					"Falls back to the `" + envTokenURL + "` environment variable.",
			},
			"telemetry_url": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Telemetry stream endpoint. Defaults to `" + client.DefaultTelemetryURL + "`. " +
					"This is a different host *and* a different response shape (columnar, not the " +
					"standard envelope) from the management API. " +
					"Falls back to the `" + envTelemetryURL + "` environment variable.",
			},
		},
	}
}

// providerModel mirrors the provider schema.
type providerModel struct {
	ClientID     types.String `tfsdk:"client_id"`
	ClientSecret types.String `tfsdk:"client_secret"`
	BaseURL      types.String `tfsdk:"base_url"`
	TokenURL     types.String `tfsdk:"token_url"`
	TelemetryURL types.String `tfsdk:"telemetry_url"`
}

func (p *starlinkProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// An unknown value here means it depends on another resource that has not
	// been applied yet. Configuring the client against a placeholder would
	// produce a baffling auth error, so say what is actually wrong.
	for _, unknown := range []struct {
		attr  string
		value types.String
		env   string
	}{
		{"client_id", cfg.ClientID, envClientID},
		{"client_secret", cfg.ClientSecret, envClientSecret},
		{"base_url", cfg.BaseURL, envBaseURL},
		{"token_url", cfg.TokenURL, envTokenURL},
		{"telemetry_url", cfg.TelemetryURL, envTelemetryURL},
	} {
		if unknown.value.IsUnknown() {
			resp.Diagnostics.AddAttributeError(
				path.Root(unknown.attr),
				"Unknown Starlink provider configuration",
				"The provider cannot be configured because "+unknown.attr+" is not known at plan time. "+
					"Resolve the value it depends on, or set the "+unknown.env+" environment variable instead.",
			)
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	clientID := stringOrEnv(cfg.ClientID, envClientID)
	clientSecret := stringOrEnv(cfg.ClientSecret, envClientSecret)

	if clientID == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("client_id"),
			"Missing Starlink API client id",
			"Set the provider's client_id attribute or the "+envClientID+" environment variable.",
		)
	}
	if clientSecret == "" {
		resp.Diagnostics.AddAttributeError(
			path.Root("client_secret"),
			"Missing Starlink API client secret",
			"Set the provider's client_secret attribute or the "+envClientSecret+" environment variable.",
		)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	api, err := client.New(client.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		BaseURL:      stringOrEnv(cfg.BaseURL, envBaseURL),
		TokenURL:     stringOrEnv(cfg.TokenURL, envTokenURL),
		TelemetryURL: stringOrEnv(cfg.TelemetryURL, envTelemetryURL),
		UserAgent:    "terraform-provider-starlink/" + p.version,
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create the Starlink API client", err.Error())
		return
	}

	resp.DataSourceData = api
	resp.ResourceData = api
}

// stringOrEnv prefers an explicit configuration value and falls back to the
// environment, so CI needs no HCL secrets.
func stringOrEnv(v types.String, envKey string) string {
	if !v.IsNull() && v.ValueString() != "" {
		return v.ValueString()
	}
	return os.Getenv(envKey)
}

func (p *starlinkProvider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		NewRouterConfigResource,
		NewRouterConfigAssignmentResource,
		NewLocalContentResource,
	}
}

func (p *starlinkProvider) DataSources(_ context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		NewUserTerminalsDataSource,
		NewServiceLinesDataSource,
		NewRouterConfigDataSource,
	}
}

// clientFromProviderData pulls the configured API client out of the framework's
// provider data, producing a clear diagnostic rather than a nil dereference if
// the wiring is ever wrong.
func clientFromProviderData(data any, diags interface{ AddError(string, string) }) *client.Client {
	if data == nil {
		return nil
	}
	api, ok := data.(*client.Client)
	if !ok {
		diags.AddError(
			"Unexpected provider data type",
			"The Starlink provider was configured with an unexpected internal type. This is a bug in the provider.",
		)
		return nil
	}
	return api
}
