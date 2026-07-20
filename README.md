# Terraform Provider for Starlink Enterprise

Manage a Starlink Enterprise fleet declaratively: router configurations, their
assignment to routers, and the captive-portal content and TLS those routers
serve.

## Why this exists

We rent out Starlink kits. Every dish ships with a router running a captive
portal: customers join an open SSID, land on a page served by the router itself
over HTTPS, and get released from the router's sandbox once they prove they
belong to the rental.

Keeping that working used to mean an imperative script that minted a token,
uploaded the portal HTML, read the certificate back out of one config to copy
into another, and PUT the result. It worked, but it had no plan step, no drift
detection, and no record of what the fleet was supposed to look like. The only
way to know what a router was serving was to go and read it.

The certificate half was worse. Getting a renewed certificate onto the routers
took a certbot Docker image, a Cloud Run job, a Cloud Scheduler trigger, a GCS
bucket holding `/etc/letsencrypt`, and a deploy-hook script that PUT the result
into the Starlink router config. That whole subsystem existed for one reason:
there was no Terraform-native way to get a certificate into a Starlink config.
There is now, so it can go.

## Usage

```hcl
terraform {
  required_providers {
    starlink = {
      source = "wifiwithoutwalls/starlink"
    }
  }
}

# Credentials come from the environment, so no secret appears in HCL or state.
provider "starlink" {}
```

### Provider configuration

Every setting falls back to an environment variable, so CI needs no HCL secrets.

| Attribute       | Environment variable      | Default                                                    |
| --------------- | ------------------------- | ---------------------------------------------------------- |
| `client_id`     | `STARLINK_CLIENT_ID`      | required                                                    |
| `client_secret` | `STARLINK_CLIENT_SECRET`  | required                                                    |
| `base_url`      | `STARLINK_API_BASE_URL`   | `https://web-api.starlink.com`                              |
| `token_url`     | `STARLINK_TOKEN_URL`      | `https://www.starlink.com/api/auth/connect/token`           |
| `telemetry_url` | `STARLINK_TELEMETRY_URL`  | `https://starlink.com/api/public/v2/telemetry/stream`       |

Those three URLs are separately overridable because they really are three
different origins. The token host is not the management host, and telemetry is
a different host *and* a different response shape again.

Prefer the environment variables for the credentials. `client_secret` is marked
sensitive, but a value set in HCL still lands in the state file.

## Certificates: `acme_certificate` straight into the router

This is the part that replaces the certbot / Cloud Run / GCS / deploy-hook
setup. Issuance, renewal, and the push into the router config all happen in one
apply:

```hcl
resource "acme_certificate" "portal" {
  account_key_pem = acme_registration.main.account_key_pem
  common_name     = "portal.beta.wifiwithoutwalls.com"

  dns_challenge {
    provider = "gcloud"
  }
}

resource "starlink_router_config" "portal" {
  nickname = "WoW Portal (beta)"

  # ... networks ...

  http_server {
    domain_name = "portal.beta.wifiwithoutwalls.com"
    tls_cert    = acme_certificate.portal.certificate_pem
    tls_key     = acme_certificate.portal.private_key_pem
  }
}
```

Three things make this safe:

**PEM in, PEM out.** `tls_cert` and `tls_key` take ordinary PEM. The API stores
base64-encoded PEM; that encoding is applied internally so nothing needs
pre-encoding. Certificate comparison is semantic (decoded PEM blocks), so a
certificate that differs only in line wrapping or a trailing newline does not
plan as a change. That matters more than it sounds: rewriting a router config
pushes to every router assigned to it, so a cosmetic diff is not a cosmetic
problem.

**The hostname and the certificate move together.** `domain_name`, `tls_cert`,
and `tls_key` all travel in a single update call. Renaming the portal hostname
is therefore atomic, instead of needing overlapping SANs to cover a window where
the router answers to the new name with the old certificate.

**The private key is treated as write-only.** Reading a router config back
returns the key as ten bullet characters (`••••••••••`), never the real key.
This is verified against the live API, not assumed. A naive provider stores that
mask, shows a permanent diff, and then writes bullet characters back, which
replaces the working key on every router serving the config. So:

- state is never populated from the key read-back; the configured value is
  authoritative,
- a masked value is refused on write, by the resource *and* again by the API
  client,
- the round trip is covered by tests that fail loudly if either guard regresses.

Omit `tls_key` entirely to rotate the certificate alone and leave the key
Starlink already holds in place.

### One certificate per environment

Each environment gets its **own** certificate. Sharing one between environments
is what let a beta dish and a production dish answer to the same hostname.

```hcl
locals {
  portal_envs = {
    beta = { domain = "portal.beta.wifiwithoutwalls.com" }
    prod = { domain = "portal.wifiwithoutwalls.com" }
  }
}

resource "acme_certificate" "portal" {
  for_each    = local.portal_envs
  common_name = each.value.domain

  dns_challenge {
    provider = "gcloud"
  }
}

resource "starlink_router_config" "portal" {
  for_each = local.portal_envs

  nickname = "WoW Portal (${each.key})"

  # ... networks ...

  http_server {
    domain_name = each.value.domain
    tls_cert    = acme_certificate.portal[each.key].certificate_pem
    tls_key     = acme_certificate.portal[each.key].private_key_pem
  }
}
```

Only the router-served portal hosts need certificates we manage. The App Hosting
domains get managed SSL from Google, and the mail domain hosts no TLS service of
ours.

See `examples/resources/starlink_router_config/resource.tf` for the full
configuration, including the sandbox allow list and the captive-portal probe
hosts.

## Importing configurations that already exist

A router config that already exists on the account **must** be adopted by
import. Recreating it would leave every dish assigned to it without a captive
portal. The import id is the Starlink config id:

```shell
terraform import 'starlink_router_config.portal["beta"]' DVC_CFG-DF-00000000-0000-0000-0000-000000000000
terraform import 'starlink_router_config.portal["prod"]' DVC_CFG-DF-11111111-1111-1111-1111-111111111111
```

Import adopts the live networks, `http_server`, certificate, and any top-level
keys the provider does not model (they land in `additional_config_json`). The
private key cannot be imported, because the API never returns it, so the first
plan after an import will show an update supplying the key from your
configuration. That is expected and is the only change it should show.

Find config ids with the `starlink_router_config` data source or the Starlink
console.

## Resources and data sources

| Type                                        | Purpose                                                     |
| ------------------------------------------- | ----------------------------------------------------------- |
| `starlink_router_config`                    | Networks, sandboxing, captive portal, TLS                    |
| `starlink_router_config_assignment`         | Assign a configuration to routers                            |
| `starlink_local_content`                    | Upload the portal HTML                                       |
| `starlink_user_terminals` (data)            | The fleet, with bonded routers and their assigned config id  |
| `starlink_service_lines` (data)             | Service lines on the account                                 |
| `starlink_router_config` (data)             | Read one configuration by id                                 |

Full reference documentation is in [`docs/`](./docs), generated by
`tfplugindocs`.

A few behaviours worth knowing:

- **Creating a `starlink_router_config` does not touch any hardware.** Nothing
  reaches a router until a `starlink_router_config_assignment` points routers at
  it. Assignment is applied all-or-nothing: if the call fails, every router
  keeps its previous configuration.
- **`starlink_local_content` is content addressed.** The hash Starlink assigns
  (MD5, base64) is computed locally at plan time, so an unchanged page produces
  no diff and no upload. Without that, every apply would mint a new content id
  and rewrite the config, churning the whole fleet to serve a byte-identical
  page.
- **Neither router configs nor uploaded content can be deleted.** The API has no
  endpoint for either. Destroying those resources removes them from state and
  emits a warning saying so, rather than pretending a deletion happened.
- **`additional_config_json` carries what this provider does not model**, chiefly
  the large family of `apply*` flags. Unknown top-level keys round-trip
  untouched, so an update cannot silently drop them.

## Out of scope, deliberately

The following are **runtime operations, not desired state**, and this provider
does not implement them. They belong in application code, which is where they
live today:

- **Sandbox client releases** (`POST /public/v2/routers/sandbox/clients`).
  Releasing a customer's phone from the sandbox is a per-device, per-rental event
  with a rolling expiry. It is not something a plan should ever converge on.
- **The sandbox heartbeat** (`PUT /public/v2/routers/sandbox/heartbeat`). This is
  a dead-man's switch: five minutes without one puts every router on the account
  into "sandbox disabled" (full internet, no captive portal), and that state
  persists until the router reboots. It has to be driven by a continuously
  running, monitored process. A tool that runs when someone types `apply` is the
  wrong shape for it, and modelling it as state would be actively dangerous.
- **Data top-ups** (`POST /public/v2/service-lines/{n}/data/top-up`). A purchase,
  and not idempotent.
- **Reboots** (`POST /public/v2/user-terminals/{id}/reboot`). An action with no
  resulting state to converge on.

## Development

Requires Go (see `go.mod`) and, for the acceptance tests, the `terraform` binary.

```shell
go build ./...
go vet ./...
golangci-lint run ./...
go test ./...            # unit tests; no network, no credentials
```

### Tests

The suite is meaningful with no Starlink credentials and never touches the live
fleet:

```shell
# Unit tests: httptest, no network.
go test -race ./...

# Acceptance tests against an in-memory fake API. Real terraform plan/apply
# cycles, including the for_each and import paths. Needs the terraform binary.
TF_ACC=1 go test ./...
```

The fake API reproduces the behaviour that breaks a naive provider (the key
reads back as bullet characters) and **rejects** any write carrying a masked
value, so a regression fails loudly instead of silently destroying a key.

Two harnesses exist because one is not enough. `terraform-plugin-testing` shims
results into the legacy state format, and that shim rejects string-keyed
resource instances outright ("for_each is not supported"), so the arrangement
the fleet is actually managed in cannot be expressed in it. `foreach_e2e_test.go`
therefore drives the `terraform` CLI directly via `dev_overrides`, and asserts
on `terraform plan -detailed-exitcode`.

Tests that hit the **live** Starlink account are skipped unless credentials are
present, and mutating ones need a second, explicit opt-in, because there is no
sandbox account and a bad router config takes customer WiFi down:

```shell
export STARLINK_CLIENT_ID=... STARLINK_CLIENT_SECRET=...
TF_ACC=1 go test ./...                                  # read-only live tests
TF_ACC=1 STARLINK_ACC_ALLOW_MUTATIONS=1 go test ./...    # writes to the real fleet
```

### Regenerating documentation

`docs/` is generated and CI fails if it is stale:

```shell
go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs generate --provider-name starlink
```

### Running the provider locally

Build it and point Terraform at the binary with `dev_overrides`, which skips
`terraform init` entirely:

```hcl
# ~/.terraformrc
provider_installation {
  dev_overrides {
    "wifiwithoutwalls/starlink" = "/path/to/directory/containing/the/binary"
  }
  direct {}
}
```

## Source of truth and the public mirror

This provider is developed in the private `WiFiWithoutWalls/monorepo` at
`tools/terraform-provider-starlink`, and mirrored one-way to the public
`WiFiWithoutWalls/terraform-provider-starlink`. The mirror exists because the
Terraform Registry only publishes from a public GitHub repository. **Nothing
ever flows back**: send changes to the monorepo subtree.

### Copybara runbook

The mirror runs automatically from
`.github/workflows/copybara-terraform-provider.yml` in the monorepo whenever
`main` changes under the subtree. To run it by hand:

```shell
# From the monorepo root. --force is needed ONLY for the very first migration,
# before Copybara has a GitOrigin-RevId baseline in the destination.
copybara migrate tools/terraform-provider-starlink/copy.bara.sky push --force

# Every run after that:
copybara migrate tools/terraform-provider-starlink/copy.bara.sky push
```

Exit code 4 means "nothing to migrate" and is a success for a path-filtered
mirror.

`core.move` maps the subtree to the public repo root, which is required rather
than cosmetic: the registry expects `go.mod`, `main.go`, `docs/`, and
`.goreleaser.yml` at the repository root, and it is what makes the subtree's own
`.github/workflows/` become the mirror's CI.

Nothing is stripped, because nothing sensitive is in the subtree. Re-verify
before the first push and any time the examples change:

```shell
cd tools/terraform-provider-starlink

# Credentials, tokens, keys. Expect no hits.
grep -rInE '(BEGIN [A-Z ]*PRIVATE KEY|api[_-]?key|Bearer [A-Za-z0-9._-]{20,})' .

# Real account identifiers. Expect only 00000000/11111111 placeholders.
grep -rIoE 'DVC_CFG-DF-[0-9a-f]{8}-[0-9a-f]{4}' .
```

The mirror workflow runs that same scan and refuses to publish if it finds
anything.

## Publishing to the Terraform Registry

These steps need a human with owner access; none of them are automated.

1. **Create the public repository.** It must be named
   `terraform-provider-starlink` (the registry derives the provider name from
   the repository name) and owned by `WiFiWithoutWalls`.

2. **Seed it via Copybara.** Run the migration with `--force` once, per the
   runbook above, or trigger the mirror workflow manually with the `force`
   input checked.

3. **Create a GPG signing key** and keep the private half safe:

   ```shell
   gpg --full-generate-key            # RSA 4096, no expiry unless you want one
   gpg --list-secret-keys --keyid-format=long
   gpg --armor --export <KEY_ID>            # public half, for the registry
   gpg --armor --export-secret-keys <KEY_ID> # private half, for the secret below
   ```

4. **Add the release secrets** to the *public* repository (Settings → Secrets and
   variables → Actions):
   - `GPG_PRIVATE_KEY`: the ASCII-armoured private key from step 3.
   - `PASSPHRASE`: that key's passphrase.

5. **Register with the Terraform Registry.** Sign in at
   [registry.terraform.io](https://registry.terraform.io) with the GitHub account
   or organisation that owns the repository, choose *Publish → Provider*, select
   `terraform-provider-starlink`, and upload the **public** GPG key from step 3.

6. **Tag a release.** The `Release` workflow runs goreleaser on any `v*` tag:

   ```shell
   git tag v0.1.0
   git push origin v0.1.0
   ```

   It produces the multi-platform zip archives, `SHA256SUMS`, and the detached
   GPG signature over that file. The registry rejects a release missing any of
   those, or one whose signature does not verify against the uploaded public key.

7. **Confirm the version appears** in the registry. It picks up new tags within
   a few minutes of the release assets being published.

Note that tags must be pushed to the **public mirror**, not the monorepo: the
mirror is what the registry watches.
