#!/usr/bin/env bash
#
# Build the provider and install it where Terraform looks for LOCAL providers,
# so `terraform init` resolves it with no registry involved at all.
#
# This is a filesystem mirror, NOT dev_overrides. dev_overrides bypasses
# `terraform init` entirely, produces no lock entries, and prints a warning on
# every command - fine at a desk, useless in CI, which is where this actually
# has to work.
#
# Terraform searches an implied mirror directory for
#   <host>/<namespace>/<type>/<version>/<os>_<arch>/terraform-provider-<type>_v<version>
# and a provider found there is never fetched from a registry. The host is just
# a namespace label; nothing is ever requested from it.
set -euo pipefail

HOST="${PROVIDER_HOST:-wifiwithoutwalls.com}"
NAMESPACE="${PROVIDER_NAMESPACE:-wow}"
TYPE="starlink"
VERSION="${PROVIDER_VERSION:-0.1.0}"

# Inside the repo, next to the Terraform root that consumes it. NOT
# ~/.terraform.d/plugins: the CLI config cannot reference that portably, because
# it does not expand "~" and an absolute path differs between a laptop and CI.
REPO_ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
BASE="${TF_PLUGIN_DIR:-$REPO_ROOT/infra/.terraform-plugins}"

OS="$(go env GOOS)"
ARCH="$(go env GOARCH)"
DEST="${BASE}/${HOST}/${NAMESPACE}/${TYPE}/${VERSION}/${OS}_${ARCH}"
BIN="terraform-provider-${TYPE}_v${VERSION}"

cd "$(dirname "$0")/.."
mkdir -p "$DEST"
go build -o "${DEST}/${BIN}" .
chmod +x "${DEST}/${BIN}"

echo "installed ${HOST}/${NAMESPACE}/${TYPE} ${VERSION} (${OS}_${ARCH})"
echo "  -> ${DEST}/${BIN}"
echo
echo "Use it with:"
echo "  terraform {"
echo "    required_providers {"
echo "      starlink = {"
echo "        source  = \"${HOST}/${NAMESPACE}/${TYPE}\""
echo "        version = \"${VERSION}\""
echo "      }"
echo "    }"
echo "  }"
