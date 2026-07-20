package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// This file drives the terraform CLI directly rather than going through
// terraform-plugin-testing.
//
// Why: terraform-plugin-testing shims every result into the legacy state
// format, and that shim rejects string-keyed resource instances outright
// ("for_each is not supported", state_shim.go) as well as child modules. So the
// one arrangement the fleet is actually managed in, for_each over an
// environment map, is exactly the arrangement its acceptance harness cannot
// express.
//
// The behaviour still has to be proven, so these tests build the provider,
// point Terraform at it with dev_overrides, and run real plan/apply cycles
// against the in-process fake API. `terraform plan -detailed-exitcode` returning
// 0 is a crisp, unambiguous assertion that there is no permanent diff.

// buildProvider compiles the provider once and returns the directory holding
// the binary, which is what dev_overrides expects.
func buildProvider(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	binary := filepath.Join(dir, "terraform-provider-starlink")

	cmd := exec.Command("go", "build", "-o", binary, ".")
	cmd.Dir = providerModuleRoot(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the provider: %v\n%s", err, out)
	}
	return dir
}

// providerModuleRoot returns the module root (the directory holding main.go).
func providerModuleRoot(t *testing.T) string {
	t.Helper()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	// Tests run in internal/provider; the module root is two levels up.
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

// terraformRunner runs terraform in an isolated working directory wired to the
// locally built provider and the fake API.
type terraformRunner struct {
	t          *testing.T
	workDir    string
	binaryDir  string
	cliConfig  string
	fakeAPIURL string
}

func newTerraformRunner(t *testing.T, fakeAPIURL string) *terraformRunner {
	t.Helper()

	if _, err := exec.LookPath("terraform"); err != nil {
		t.Skip("terraform binary not found on PATH")
	}

	binaryDir := buildProvider(t)
	workDir := t.TempDir()

	// dev_overrides lets Terraform load a locally built provider with no
	// registry and no `terraform init`.
	cliConfig := filepath.Join(t.TempDir(), "dev.tfrc")
	contents := fmt.Sprintf(`provider_installation {
  dev_overrides {
    "wifiwithoutwalls/starlink" = %q
  }
  direct {}
}
`, binaryDir)
	if err := os.WriteFile(cliConfig, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing CLI config: %v", err)
	}

	return &terraformRunner{
		t: t, workDir: workDir, binaryDir: binaryDir,
		cliConfig: cliConfig, fakeAPIURL: fakeAPIURL,
	}
}

func (r *terraformRunner) writeConfig(hcl string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.workDir, "main.tf"), []byte(hcl), 0o600); err != nil {
		r.t.Fatalf("writing main.tf: %v", err)
	}
}

// run executes terraform and returns stdout, stderr, and the exit code.
func (r *terraformRunner) run(args ...string) (string, string, int) {
	r.t.Helper()

	cmd := exec.Command("terraform", args...)
	cmd.Dir = r.workDir
	cmd.Env = append(os.Environ(),
		"TF_CLI_CONFIG_FILE="+r.cliConfig,
		"TF_IN_AUTOMATION=1",
		envClientID+"=fake-id",
		envClientSecret+"=fake-secret",
		envBaseURL+"="+r.fakeAPIURL,
		envTokenURL+"="+r.fakeAPIURL+"/token",
		envTelemetryURL+"="+r.fakeAPIURL+"/telemetry",
	)

	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	code := 0
	var exitErr *exec.ExitError
	if err != nil {
		if ok := asExitError(err, &exitErr); ok {
			code = exitErr.ExitCode()
		} else {
			r.t.Fatalf("running terraform %v: %v\n%s", args, err, stderr.String())
		}
	}
	return stdout.String(), stderr.String(), code
}

func asExitError(err error, target **exec.ExitError) bool {
	if e, ok := err.(*exec.ExitError); ok { //nolint:errorlint // exact type is what we need
		*target = e
		return true
	}
	return false
}

func (r *terraformRunner) apply() {
	r.t.Helper()
	_, stderr, code := r.run("apply", "-auto-approve", "-no-color")
	if code != 0 {
		r.t.Fatalf("terraform apply failed (exit %d):\n%s", code, stderr)
	}
}

// planIsEmpty reports whether terraform sees no changes. -detailed-exitcode
// returns 0 for no changes, 2 for changes present.
func (r *terraformRunner) planIsEmpty() (bool, string) {
	r.t.Helper()
	stdout, stderr, code := r.run("plan", "-detailed-exitcode", "-no-color")
	switch code {
	case 0:
		return true, ""
	case 2:
		return false, stdout + stderr
	default:
		r.t.Fatalf("terraform plan errored (exit %d):\n%s", code, stderr)
		return false, ""
	}
}

func (r *terraformRunner) stateJSON() map[string]any {
	r.t.Helper()
	stdout, stderr, code := r.run("show", "-json")
	if code != 0 {
		r.t.Fatalf("terraform show failed:\n%s", stderr)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		r.t.Fatalf("parsing terraform show output: %v", err)
	}
	return out
}

// TestE2EForEachPerEnvironment is the verification for the arrangement the
// fleet is actually managed in: one certificate and one router config per
// environment, composed with for_each over an env map.
//
// It proves the whole chain in one run: for_each keys resolve at plan time, a
// distinct certificate lands on each environment, the masked private key
// read-back survives a refresh, and a second plan is genuinely empty.
func TestE2EForEachPerEnvironment(t *testing.T) {
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC=1 to run the end-to-end Terraform tests")
	}

	fake := newFakeAPI(t)
	runner := newTerraformRunner(t, fake.URL)

	betaCert, betaKey := generateSelfSigned("portal.beta.wifiwithoutwalls.com")
	prodCert, prodKey := generateSelfSigned("portal.wifiwithoutwalls.com")

	config := `
terraform {
  required_providers {
    starlink = {
      source = "wifiwithoutwalls/starlink"
    }
  }
}

provider "starlink" {}

locals {
  portal_envs = {
    beta = {
      domain   = "portal.beta.wifiwithoutwalls.com"
      cert_pem = ` + hclString(betaCert) + `
      key_pem  = ` + hclString(betaKey) + `
    }
    prod = {
      domain   = "portal.wifiwithoutwalls.com"
      cert_pem = ` + hclString(prodCert) + `
      key_pem  = ` + hclString(prodKey) + `
    }
  }
}

resource "starlink_router_config" "portal" {
  for_each = local.portal_envs

  nickname = "WoW Portal (${each.key})"

  network {
    landing                   = "https://${each.value.domain}"
    sandbox_enabled           = true
    sandbox_domain_allow_list = ["wifiwithoutwalls.com", "js.stripe.com"]

    basic_service_set {
      ssid = "WiFiWithoutWalls.com"
      band = "RF_2GHZ"
    }

    basic_service_set {
      ssid = "WiFiWithoutWalls.com"
      band = "RF_5GHZ"
    }

    dns_static_entry {
      domains   = ["captive.apple.com", "connectivitycheck.gstatic.com"]
      addresses = ["192.168.1.1"]
    }
  }

  http_server {
    domain_name = each.value.domain
    tls_cert    = each.value.cert_pem
    tls_key     = each.value.key_pem
  }

  additional_config_json = jsonencode({
    setupComplete   = true
    applyNetworks   = true
    applyHttpServer = true
  })
}
`
	runner.writeConfig(config)
	runner.apply()

	// The masked key comes back on every refresh. If it were stored, this plan
	// would never be empty.
	empty, diff := runner.planIsEmpty()
	if !empty {
		t.Fatalf("plan was not empty after apply; the masked key read-back is producing a permanent diff:\n%s", diff)
	}

	// The whole state must be free of bullet characters.
	stateBytes, err := json.Marshal(runner.stateJSON())
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if strings.Contains(string(stateBytes), "•") {
		t.Fatal("Starlink's secret mask reached Terraform state")
	}

	// Two distinct configs, each with its OWN certificate. A shared certificate
	// is what let a beta dish and a production dish answer to the same hostname.
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.configs) != 2 {
		t.Fatalf("the fake API holds %d configs, want 2 (one per environment)", len(fake.configs))
	}

	certsByDomain := map[string]string{}
	for _, cfg := range fake.configs {
		httpServer, _ := cfg.Body["httpServer"].(map[string]any)
		tls, _ := httpServer["tls"].(map[string]any)
		domain, _ := httpServer["domainName"].(string)
		cert, _ := tls["cert"].(string)
		certsByDomain[domain] = cert
	}

	for domain, wantPEM := range map[string]string{
		"portal.beta.wifiwithoutwalls.com": betaCert,
		"portal.wifiwithoutwalls.com":      prodCert,
	} {
		got, ok := certsByDomain[domain]
		if !ok {
			t.Errorf("no config was written for %s", domain)
			continue
		}
		want, err := encodeForCompare(wantPEM)
		if err != nil {
			t.Fatalf("encoding: %v", err)
		}
		if got != want {
			t.Errorf("%s did not receive its own certificate", domain)
		}
	}
	if certsByDomain["portal.beta.wifiwithoutwalls.com"] == certsByDomain["portal.wifiwithoutwalls.com"] {
		t.Error("both environments received the SAME certificate; each must have its own")
	}

	if len(fake.rejectedKeys) > 0 {
		t.Fatalf("the provider wrote masked material back to the API: %v", fake.rejectedKeys)
	}
}

// TestE2EForEachAdoptsExistingConfigs covers the migration that actually has to
// happen: the two portal configs already exist on the account, so they must be
// imported into the for_each addresses rather than recreated. Recreating them
// would leave every dish without a portal.
func TestE2EForEachAdoptsExistingConfigs(t *testing.T) {
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC=1 to run the end-to-end Terraform tests")
	}

	fake := newFakeAPI(t)
	runner := newTerraformRunner(t, fake.URL)

	betaCert, betaKey := generateSelfSigned("portal.beta.wifiwithoutwalls.com")
	prodCert, prodKey := generateSelfSigned("portal.wifiwithoutwalls.com")

	const betaID = "DVC_CFG-DF-fake-beta"
	const prodID = "DVC_CFG-DF-fake-prod"
	fake.seedConfig(betaID, "WoW Portal (beta)", "portal.beta.wifiwithoutwalls.com", betaCert, betaKey)
	fake.seedConfig(prodID, "WoW Portal (prod)", "portal.wifiwithoutwalls.com", prodCert, prodKey)

	config := `
terraform {
  required_providers {
    starlink = {
      source = "wifiwithoutwalls/starlink"
    }
  }
}

provider "starlink" {}

locals {
  portal_envs = {
    beta = {
      domain   = "portal.beta.wifiwithoutwalls.com"
      cert_pem = ` + hclString(betaCert) + `
      key_pem  = ` + hclString(betaKey) + `
    }
    prod = {
      domain   = "portal.wifiwithoutwalls.com"
      cert_pem = ` + hclString(prodCert) + `
      key_pem  = ` + hclString(prodKey) + `
    }
  }
}

resource "starlink_router_config" "portal" {
  for_each = local.portal_envs

  nickname = "WoW Portal (${each.key})"

  network {
    landing                   = "https://${each.value.domain}"
    sandbox_enabled           = true
    sandbox_domain_allow_list = ["example.com"]

    basic_service_set {
      ssid = "WiFiWithoutWalls.com"
      band = "RF_2GHZ"
    }
  }

  http_server {
    domain_name = each.value.domain
    tls_cert    = each.value.cert_pem
    tls_key     = each.value.key_pem
  }

  additional_config_json = jsonencode({
    setupComplete   = true
    applyNetworks   = true
    applyHttpServer = true
  })
}
`
	runner.writeConfig(config)

	// Adopt both existing configs into their for_each addresses.
	for key, id := range map[string]string{"beta": betaID, "prod": prodID} {
		address := fmt.Sprintf(`starlink_router_config.portal["%s"]`, key)
		_, stderr, code := runner.run("import", "-no-color", address, id)
		if code != 0 {
			t.Fatalf("importing %s as %s failed (exit %d):\n%s", id, address, code, stderr)
		}
	}

	runner.apply()

	empty, diff := runner.planIsEmpty()
	if !empty {
		t.Fatalf("plan was not empty after adopting the existing configs:\n%s", diff)
	}

	// The originals must still be the same objects. Any new config id means a
	// dish somewhere lost its portal.
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.configs) != 2 {
		t.Fatalf("the fake API holds %d configs, want the original 2: the existing configs were recreated, not adopted", len(fake.configs))
	}
	for _, id := range []string{betaID, prodID} {
		if _, ok := fake.configs[id]; !ok {
			t.Errorf("pre-existing config %s no longer exists; it was replaced rather than adopted", id)
		}
	}
}

// hclString renders a Go string as an HCL heredoc-safe quoted string.
func hclString(s string) string {
	encoded, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
