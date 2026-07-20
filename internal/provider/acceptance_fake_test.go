package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

// encodeForCompare renders PEM the way it appears on the wire.
func encodeForCompare(pemText string) (string, error) {
	return client.EncodePEM(pemText)
}

// These acceptance tests run REAL Terraform (plan, apply, refresh, import)
// against the in-process fake API in fakeapi_test.go. They need TF_ACC=1 and a
// terraform binary, but no credentials and no live fleet, so CI can run them on
// every push.
//
// They exist because the behaviours that matter most here are lifecycle
// behaviours. A unit test can show that a masked key is not stored; only a real
// plan/apply/refresh cycle can show that it does not produce a permanent diff.

// NOTE: the per-environment for_each arrangement is verified in
// foreach_e2e_test.go instead of here. terraform-plugin-testing shims results
// into the legacy state format, and that shim rejects string-keyed resource
// instances outright, so this harness cannot express for_each at all.

// A hostname rename must move the certificate with it in ONE update call.
// Splitting them would leave the router serving the new name with the old
// certificate for as long as the gap lasts.
func TestAccFakeRouterConfigRenameIsSingleUpdate(t *testing.T) {
	fake := newFakeAPI(t)
	useFakeAPI(t, fake)

	oldCert, oldKey := generateSelfSigned("portal.beta.wifiwithoutwalls.com")
	newCert, newKey := generateSelfSigned("portal.new.wifiwithoutwalls.com")

	single := func(domain, cert, key string) string {
		return fmt.Sprintf(`
resource "starlink_router_config" "portal" {
  nickname = "WoW Portal"

  network {
    sandbox_enabled = true
    basic_service_set {
      ssid = "WiFiWithoutWalls.com"
      band = "RF_2GHZ"
    }
  }

  http_server {
    domain_name = %[1]q
    tls_cert    = %[2]q
    tls_key     = %[3]q
  }
}
`, domain, cert, key)
	}

	var putsBeforeRename int

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: single("portal.beta.wifiwithoutwalls.com", oldCert, oldKey),
				Check: func(*terraform.State) error {
					putsBeforeRename = fake.putCount()
					return nil
				},
			},
			{
				// Hostname and certificate change together.
				Config: single("portal.new.wifiwithoutwalls.com", newCert, newKey),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("starlink_router_config.portal",
						"http_server.domain_name", "portal.new.wifiwithoutwalls.com"),
				),
			},
		},
	})

	puts := fake.putsSince(putsBeforeRename)
	if len(puts) != 1 {
		t.Fatalf("the rename took %d config writes, want exactly 1 so the hostname and certificate move atomically", len(puts))
	}
	if puts[0].DomainName != "portal.new.wifiwithoutwalls.com" {
		t.Errorf("the single write carried domain %q, want the new hostname", puts[0].DomainName)
	}
	if !puts[0].HasKey {
		t.Error("the single write did not carry the private key; cert and key must travel together")
	}
	expectedCert, err := encodeForCompare(newCert)
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}
	if puts[0].CertSHA != expectedCert {
		t.Error("the single write did not carry the new certificate")
	}
}

// The two portal configs already exist on the real account. They MUST be
// adopted by import: recreating them would leave every dish without a portal.
func TestAccFakeRouterConfigImportExisting(t *testing.T) {
	fake := newFakeAPI(t)
	useFakeAPI(t, fake)

	const existingID = "DVC_CFG-DF-fake-existing"
	cert, key := generateSelfSigned("portal.beta.wifiwithoutwalls.com")
	fake.seedConfig(existingID, "WoW Portal (beta)", "portal.beta.wifiwithoutwalls.com", cert, key)

	config := fmt.Sprintf(`
resource "starlink_router_config" "portal" {
  nickname = "WoW Portal (beta)"

  network {
    landing                   = "https://portal.beta.wifiwithoutwalls.com"
    sandbox_enabled           = true
    sandbox_domain_allow_list = ["example.com"]

    basic_service_set {
      ssid = "WiFiWithoutWalls.com"
      band = "RF_2GHZ"
    }
  }

  http_server {
    domain_name = "portal.beta.wifiwithoutwalls.com"
    tls_cert    = %[1]q
    tls_key     = %[2]q
  }

  additional_config_json = jsonencode({
    setupComplete   = true
    applyNetworks   = true
    applyHttpServer = true
  })
}
`, cert, key)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:        config,
				ResourceName:  "starlink_router_config.portal",
				ImportState:   true,
				ImportStateId: existingID,
				// Persist the imported state so the following steps plan
				// against the adopted config. ImportStateVerify is not used:
				// there is no prior applied state to compare against, and the
				// API can never return the private key anyway.
				ImportStatePersist: true,
			},
			{
				// After adopting the existing config, the only change should be
				// supplying the key Terraform now owns. Nothing may be
				// destroyed and recreated.
				Config: config,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("starlink_router_config.portal",
							plancheck.ResourceActionUpdate),
					},
				},
			},
			{
				Config: config,
				// PlanOnly fails the step if the plan is not empty.
				PlanOnly: true,
			},
		},
	})

	// The seeded config must still be the same object: adopted, never replaced.
	fake.mu.Lock()
	_, stillThere := fake.configs[existingID]
	fake.mu.Unlock()
	if !stillThere {
		t.Fatal("the pre-existing config was replaced rather than adopted; every dish would have lost its portal")
	}
}

// Unchanged portal content must be a genuine no-op: no upload, no config
// rewrite, no fleet churn.
func TestAccFakeLocalContentIsContentAddressed(t *testing.T) {
	fake := newFakeAPI(t)
	useFakeAPI(t, fake)

	const config = `
resource "starlink_local_content" "portal" {
  filename = "wow-portal.html"
  content  = "<!doctype html><title>portal</title>"
}
`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrSet("starlink_local_content.portal", "file_content_id"),
					resource.TestCheckResourceAttrSet("starlink_local_content.portal", "content_hash"),
				),
			},
			{
				Config: config,
				// PlanOnly fails the step if the plan is not empty.
				PlanOnly: true,
			},
		},
	})

	if len(fake.content) != 1 {
		t.Errorf("%d uploads occurred, want 1: identical content must not re-upload", len(fake.content))
	}
}

func TestAccFakeUserTerminalsDataSource(t *testing.T) {
	fake := newFakeAPI(t)
	useFakeAPI(t, fake)

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "starlink_user_terminals" "all" {}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.starlink_user_terminals.all", "user_terminals.#", "2"),
				resource.TestCheckResourceAttr("data.starlink_user_terminals.all",
					"user_terminals.0.routers.0.router_id", "r-1"),
			),
		}},
	})
	_ = fake
}
