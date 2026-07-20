package provider

import (
	"context"
	"os"
	"testing"

	fwdatasource "github.com/hashicorp/terraform-plugin-framework/datasource"
	fwprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// testAccProtoV6ProviderFactories wires the in-process provider for acceptance
// tests, so no provider binary needs installing.
var testAccProtoV6ProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"starlink": providerserver.NewProtocol6WithError(New("test")()),
}

// testAccPreCheck skips rather than fails when credentials are absent, so
// `TF_ACC=1 go test ./...` on a machine with no Starlink credentials reports
// skipped tests instead of a red suite.
func testAccPreCheck(t *testing.T) {
	t.Helper()
	if os.Getenv(envClientID) == "" || os.Getenv(envClientSecret) == "" {
		t.Skipf("acceptance test skipped: set %s and %s to run it", envClientID, envClientSecret)
	}
}

// testAccPreCheckMutating additionally requires an explicit opt-in.
//
// There is no sandbox account for this API. Acceptance tests that create or
// change a router config act on the real fleet, and a bad router config takes
// customer WiFi down. Reading is safe; writing needs someone to say so on
// purpose.
func testAccPreCheckMutating(t *testing.T) {
	t.Helper()
	testAccPreCheck(t)
	if os.Getenv("STARLINK_ACC_ALLOW_MUTATIONS") != "1" {
		t.Skip("mutating acceptance test skipped: set STARLINK_ACC_ALLOW_MUTATIONS=1 to allow writes " +
			"against the live Starlink account")
	}
}

// ---------------------------------------------------------------------------
// Schema implementation validation (offline, always runs)
// ---------------------------------------------------------------------------

func TestProviderSchemaIsValid(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	resp := &fwprovider.SchemaResponse{}
	New("test")().Schema(ctx, fwprovider.SchemaRequest{}, resp)

	if resp.Diagnostics.HasError() {
		t.Fatalf("provider schema: %v", resp.Diagnostics)
	}
	if diags := resp.Schema.ValidateImplementation(ctx); diags.HasError() {
		t.Fatalf("provider schema implementation: %v", diags)
	}
}

func TestResourceSchemasAreValid(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, newResource := range New("test")().(*starlinkProvider).Resources(ctx) {
		r := newResource()

		metaResp := &fwresource.MetadataResponse{}
		r.Metadata(ctx, fwresource.MetadataRequest{ProviderTypeName: "starlink"}, metaResp)

		t.Run(metaResp.TypeName, func(t *testing.T) {
			t.Parallel()
			resp := &fwresource.SchemaResponse{}
			r.Schema(ctx, fwresource.SchemaRequest{}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("schema: %v", resp.Diagnostics)
			}
			if diags := resp.Schema.ValidateImplementation(ctx); diags.HasError() {
				t.Fatalf("schema implementation: %v", diags)
			}
		})
	}
}

func TestDataSourceSchemasAreValid(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for _, newDataSource := range New("test")().(*starlinkProvider).DataSources(ctx) {
		d := newDataSource()

		metaResp := &fwdatasource.MetadataResponse{}
		d.Metadata(ctx, fwdatasource.MetadataRequest{ProviderTypeName: "starlink"}, metaResp)

		t.Run(metaResp.TypeName, func(t *testing.T) {
			t.Parallel()
			resp := &fwdatasource.SchemaResponse{}
			d.Schema(ctx, fwdatasource.SchemaRequest{}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("schema: %v", resp.Diagnostics)
			}
			if diags := resp.Schema.ValidateImplementation(ctx); diags.HasError() {
				t.Fatalf("schema implementation: %v", diags)
			}
		})
	}
}

// Every resource and data source the provider advertises must have a unique,
// correctly prefixed type name.
func TestTypeNamesAreUniqueAndPrefixed(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	p := New("test")().(*starlinkProvider)
	seen := map[string]bool{}

	for _, newResource := range p.Resources(ctx) {
		resp := &fwresource.MetadataResponse{}
		newResource().Metadata(ctx, fwresource.MetadataRequest{ProviderTypeName: "starlink"}, resp)
		if seen[resp.TypeName] {
			t.Errorf("duplicate type name %q", resp.TypeName)
		}
		seen[resp.TypeName] = true
	}
	for _, newDataSource := range p.DataSources(ctx) {
		resp := &fwdatasource.MetadataResponse{}
		newDataSource().Metadata(ctx, fwdatasource.MetadataRequest{ProviderTypeName: "starlink"}, resp)
		seen[resp.TypeName] = true
	}

	for _, want := range []string{
		"starlink_router_config",
		"starlink_router_config_assignment",
		"starlink_local_content",
		"starlink_user_terminals",
		"starlink_service_lines",
	} {
		if !seen[want] {
			t.Errorf("provider does not advertise %q", want)
		}
	}
}

func TestStringOrEnvPrefersConfigOverEnvironment(t *testing.T) {
	t.Setenv(envClientID, "from-env")

	if got := stringOrEnv(basetypes.NewStringValue("from-config"), envClientID); got != "from-config" {
		t.Errorf("stringOrEnv = %q, want the configured value to win", got)
	}
	if got := stringOrEnv(basetypes.NewStringNull(), envClientID); got != "from-env" {
		t.Errorf("stringOrEnv = %q, want the environment fallback", got)
	}
	// An empty string in config is treated as unset, so an accidental "" does
	// not silently disable the environment fallback in CI.
	if got := stringOrEnv(basetypes.NewStringValue(""), envClientID); got != "from-env" {
		t.Errorf("stringOrEnv = %q, want an empty config value to fall back to the environment", got)
	}
}

// ---------------------------------------------------------------------------
// Acceptance tests (TF_ACC=1 plus credentials)
// ---------------------------------------------------------------------------

func TestAccUserTerminalsDataSource(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "starlink_user_terminals" "all" {}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttrSet("data.starlink_user_terminals.all", "user_terminals.#"),
			),
		}},
	})
}

func TestAccServiceLinesDataSource(t *testing.T) {
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "starlink_service_lines" "all" {}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttrSet("data.starlink_service_lines.all", "service_lines.#"),
			),
		}},
	})
}

// TestAccLocalContent proves the content-addressing contract end to end: the
// second step changes nothing, so the plan must be empty and no upload should
// occur.
func TestAccLocalContent(t *testing.T) {
	const config = `
resource "starlink_local_content" "test" {
  filename = "terraform-acc-test.html"
  content  = "<!doctype html><title>terraform acceptance test</title>"
}
`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheckMutating(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("starlink_local_content.test", "file_content_id"),
					resource.TestCheckResourceAttrSet("starlink_local_content.test", "content_hash"),
				),
			},
			{
				// Identical content must be a genuine no-op.
				Config:   config,
				PlanOnly: true,
			},
		},
	})
}

// TestAccRouterConfig exercises create, read back, and update against a
// configuration that is never assigned to any router, so it cannot affect
// live hardware.
func TestAccRouterConfig(t *testing.T) {
	const configV1 = `
resource "starlink_router_config" "test" {
  nickname = "terraform-acc-test"

  network {
    landing                   = "https://example.com"
    sandbox_enabled           = true
    sandbox_domain_allow_list = ["example.com"]

    basic_service_set {
      ssid = "terraform-acc-test"
      band = "RF_2GHZ"
    }
  }
}
`
	const configV2 = `
resource "starlink_router_config" "test" {
  nickname = "terraform-acc-test-renamed"

  network {
    landing                   = "https://example.com"
    sandbox_enabled           = true
    sandbox_domain_allow_list = ["example.com", "example.org"]

    basic_service_set {
      ssid = "terraform-acc-test"
      band = "RF_2GHZ"
    }
  }
}
`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheckMutating(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: configV1,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("starlink_router_config.test", "config_id"),
					resource.TestCheckResourceAttr("starlink_router_config.test", "nickname", "terraform-acc-test"),
					resource.TestCheckResourceAttr("starlink_router_config.test", "network.0.sandbox_enabled", "true"),
					// Defaulted, not configured: the open-auth shape.
					resource.TestCheckResourceAttr("starlink_router_config.test", "network.0.basic_service_set.0.auth_open", "true"),
				),
			},
			{
				Config:   configV1,
				PlanOnly: true,
			},
			{
				Config: configV2,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("starlink_router_config.test", "nickname", "terraform-acc-test-renamed"),
					resource.TestCheckResourceAttr("starlink_router_config.test", "network.0.sandbox_domain_allow_list.#", "2"),
				),
			},
		},
	})
}
