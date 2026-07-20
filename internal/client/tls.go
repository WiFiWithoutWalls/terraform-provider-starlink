package client

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"strings"
)

// The Starlink router config stores TLS material under `httpServer.tls` as two
// fields, `cert` and `key`, each holding **base64-encoded PEM** rather than raw
// PEM. Verified against the live API: the beta portal config's `cert` is a
// 6460-character base64 string that decodes to 4845 bytes beginning
// `-----BEGIN CERTIFICATE-----` and containing four chained certificate blocks
// and no private key.
//
// Callers of this package supply ordinary PEM. The base64 layer is an encoding
// detail of the wire format and is handled here.

// Observed against the live account: the private key reads back as a run of
// exactly ten U+2022 BULLET characters (30 bytes). IsMasked deliberately does
// not depend on that length, so a change in how many bullets Starlink returns
// cannot turn the guard off.

// EncodePEM prepares PEM material for the wire.
//
// It accepts either raw PEM (the normal case, e.g. an acme_certificate's
// certificate_pem) or a value that is already base64-encoded PEM, which is what
// a config read hands back. Accepting both means a value copied out of the data
// source, or carried over from the older imperative tooling, does not fail in a
// confusing way.
func EncodePEM(input string) (string, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", nil
	}
	if IsMasked(trimmed) {
		return "", terminalErr(0, "starlink: refusing to encode Starlink's secret mask as PEM; "+
			"this value came from a config read-back, not from a real certificate or key")
	}

	// Raw PEM: encode it.
	if strings.Contains(trimmed, "-----BEGIN") {
		return base64.StdEncoding.EncodeToString([]byte(normalizePEM(trimmed))), nil
	}

	// Already base64: verify it really decodes to PEM before passing it on, so
	// a typo cannot be silently shipped to the fleet as a certificate.
	decoded, err := base64.StdEncoding.DecodeString(stripWhitespace(trimmed))
	if err == nil && bytes.Contains(decoded, []byte("-----BEGIN")) {
		return base64.StdEncoding.EncodeToString([]byte(normalizePEM(string(decoded)))), nil
	}

	return "", terminalErr(0, "starlink: value is neither PEM (no -----BEGIN block) nor "+
		"base64-encoded PEM; supply the certificate or key in PEM form")
}

// DecodePEM turns the wire form back into PEM. A masked value decodes to the
// empty string: there is nothing real behind it.
func DecodePEM(wire string) (string, error) {
	trimmed := strings.TrimSpace(wire)
	if trimmed == "" || IsMasked(trimmed) {
		return "", nil
	}
	decoded, err := base64.StdEncoding.DecodeString(stripWhitespace(trimmed))
	if err != nil {
		// Some deployments may hold raw PEM; tolerate it rather than failing a
		// read on material we can plainly recognise.
		if strings.Contains(trimmed, "-----BEGIN") {
			return normalizePEM(trimmed), nil
		}
		return "", terminalErr(0, "starlink: TLS material was not valid base64: %v", err)
	}
	return normalizePEM(string(decoded)), nil
}

// PEMEqual reports whether two PEM strings carry the same blocks, ignoring
// whitespace, line-ending, and trailing-newline differences.
//
// This is what stops a certificate that differs only in formatting from
// planning as a change. Rewriting a router config pushes to every router using
// it, so a cosmetic diff is not a cosmetic problem.
func PEMEqual(a, b string) bool {
	blocksA, okA := pemBlocks(a)
	blocksB, okB := pemBlocks(b)
	if !okA || !okB {
		// Undecodable material falls back to a whitespace-insensitive compare
		// rather than silently declaring two unknown values equal.
		return stripWhitespace(a) == stripWhitespace(b)
	}
	if len(blocksA) != len(blocksB) {
		return false
	}
	for i := range blocksA {
		if blocksA[i].Type != blocksB[i].Type {
			return false
		}
		if !bytes.Equal(blocksA[i].Bytes, blocksB[i].Bytes) {
			return false
		}
	}
	return true
}

// pemBlocks decodes every PEM block in s.
func pemBlocks(s string) ([]*pem.Block, bool) {
	rest := []byte(s)
	var blocks []*pem.Block
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		blocks = append(blocks, block)
	}
	return blocks, len(blocks) > 0
}

// normalizePEM re-encodes PEM through the standard encoder so line wrapping and
// trailing newlines are consistent, leaving unrecognised input untouched.
func normalizePEM(s string) string {
	blocks, ok := pemBlocks(s)
	if !ok {
		return s
	}
	var buf bytes.Buffer
	for _, block := range blocks {
		if err := pem.Encode(&buf, block); err != nil {
			return s
		}
	}
	return buf.String()
}

func stripWhitespace(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r':
			return -1
		}
		return r
	}, s)
}

// DescribeMask returns a short description of the masked value, for messages
// that need to explain what came back without printing secret-shaped material.
func DescribeMask(s string) string {
	return fmt.Sprintf("%d masked characters", len([]rune(strings.TrimSpace(s))))
}
