//go:build tools

// Package tools pins the code-generation binaries this repository uses, so
// `go run` picks the same version everywhere including CI.
package tools

import (
	_ "github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs"
)
