package client

import (
	"encoding/base64"
	"strings"
	"testing"
)

// A syntactically valid PEM block. The bytes are meaningless; only the framing
// matters for the encoding layer.
const samplePEM = `-----BEGIN CERTIFICATE-----
MIIBhTCCASugAwIBAgIQIRi6zePL6mKjOipn+dNuaTAKBggqhkjOPQQDAjASMRAw
DgYDVQQKEwdBY21lIENvMB4XDTE3MTAyMDE5NDMwNloXDTE4MTAyMDE5NDMwNlow
EjEQMA4GA1UEChMHQWNtZSBDbzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABD0d
7VNhbWvZLWPuj/RtHFjvtJBEwOkhbN/BnnE8rnZR8+sbwnc/KhCk3FhnpHZnQz7B
5aETbbIgmuvewdjvSBSjYzBhMA4GA1UdDwEB/wQEAwICpDATBgNVHSUEDDAKBggr
BgEFBQcDATAPBgNVHRMBAf8EBTADAQH/MCkGA1UdEQQiMCCCDmxvY2FsaG9zdDo1
NDUzgg4xMjcuMC4wLjE6NTQ1MzAKBggqhkjOPQQDAgNIADBFAiEA2zpJEPQyz6/l
Wf86aX6PepsntZv2GYlA5UpabfT2EZICICpJ5h/iI+i341gBmLiAFQOyTDT+/wQc
6MF9+Yw1Yy0t
-----END CERTIFICATE-----
`

func TestEncodePEMAcceptsRawPEM(t *testing.T) {
	t.Parallel()

	// Callers pass ordinary PEM (an acme_certificate's certificate_pem); the
	// base64 layer the API wants is applied here, not by the caller.
	encoded, err := EncodePEM(samplePEM)
	if err != nil {
		t.Fatalf("EncodePEM: %v", err)
	}
	if strings.Contains(encoded, "-----BEGIN") {
		t.Error("the result still contains raw PEM framing; it should be base64")
	}

	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("the result was not valid base64: %v", err)
	}
	if !strings.Contains(string(decoded), "-----BEGIN CERTIFICATE-----") {
		t.Error("the encoded value does not decode back to PEM")
	}
}

// A value copied out of a config read (or the older imperative tooling) is
// already base64. Accepting it avoids a baffling failure during migration.
func TestEncodePEMAcceptsAlreadyBase64(t *testing.T) {
	t.Parallel()

	preEncoded := base64.StdEncoding.EncodeToString([]byte(samplePEM))
	encoded, err := EncodePEM(preEncoded)
	if err != nil {
		t.Fatalf("EncodePEM: %v", err)
	}

	decoded, err := DecodePEM(encoded)
	if err != nil {
		t.Fatalf("DecodePEM: %v", err)
	}
	if !PEMEqual(decoded, samplePEM) {
		t.Error("a pre-encoded value did not survive the round trip")
	}
}

func TestEncodePEMRejectsGarbage(t *testing.T) {
	t.Parallel()

	for _, input := range []string{
		"this is not a certificate",
		"////not base64 and not pem////",
	} {
		if _, err := EncodePEM(input); err == nil {
			t.Errorf("EncodePEM(%q) succeeded; a typo must not be shipped to the fleet as a certificate", input)
		}
	}
}

// Encoding the mask would be the worst possible outcome: bullet characters
// written to every router as a certificate or key.
func TestEncodePEMRejectsTheMask(t *testing.T) {
	t.Parallel()

	// Exactly what the live API returns for httpServer.tls.key.
	const mask = "••••••••••"
	_, err := EncodePEM(mask)
	if err == nil {
		t.Fatal("EncodePEM accepted Starlink's secret mask")
	}
	if !strings.Contains(err.Error(), "mask") {
		t.Errorf("error = %q, want it to name the mask", err.Error())
	}
}

func TestEncodePEMEmptyIsEmpty(t *testing.T) {
	t.Parallel()

	got, err := EncodePEM("   ")
	if err != nil {
		t.Fatalf("EncodePEM: %v", err)
	}
	if got != "" {
		t.Errorf("EncodePEM(whitespace) = %q, want empty", got)
	}
}

func TestDecodePEMMaskDecodesToEmpty(t *testing.T) {
	t.Parallel()

	// There is nothing real behind the mask, so it must not surface as content.
	got, err := DecodePEM("••••••••••")
	if err != nil {
		t.Fatalf("DecodePEM: %v", err)
	}
	if got != "" {
		t.Errorf("DecodePEM(mask) = %q, want empty", got)
	}
}

func TestDecodePEMToleratesRawPEM(t *testing.T) {
	t.Parallel()

	got, err := DecodePEM(samplePEM)
	if err != nil {
		t.Fatalf("DecodePEM: %v", err)
	}
	if !PEMEqual(got, samplePEM) {
		t.Error("raw PEM was not passed through")
	}
}

// Formatting differences must not read as a change: rewriting a router config
// pushes to every router using it.
func TestPEMEqualIgnoresFormatting(t *testing.T) {
	t.Parallel()

	crlf := strings.ReplaceAll(samplePEM, "\n", "\r\n")
	noTrailing := strings.TrimRight(samplePEM, "\n")

	if !PEMEqual(samplePEM, crlf) {
		t.Error("CRLF line endings were treated as a different certificate")
	}
	if !PEMEqual(samplePEM, noTrailing) {
		t.Error("a missing trailing newline was treated as a different certificate")
	}
	if !PEMEqual(samplePEM, samplePEM) {
		t.Error("a certificate did not equal itself")
	}
}

func TestPEMEqualDetectsRealDifference(t *testing.T) {
	t.Parallel()

	// Flip a byte in the payload: genuinely different material.
	altered := strings.Replace(samplePEM, "MIIBhTCCASug", "MIIBhTCCASuh", 1)
	if PEMEqual(samplePEM, altered) {
		t.Error("two different certificates compared equal")
	}
	if PEMEqual(samplePEM, "") {
		t.Error("a certificate compared equal to nothing")
	}
}

// Round-tripping through the wire form must preserve the material exactly,
// because the far end of this is a live certificate on customer hardware.
func TestPEMRoundTrip(t *testing.T) {
	t.Parallel()

	encoded, err := EncodePEM(samplePEM)
	if err != nil {
		t.Fatalf("EncodePEM: %v", err)
	}
	decoded, err := DecodePEM(encoded)
	if err != nil {
		t.Fatalf("DecodePEM: %v", err)
	}
	if !PEMEqual(samplePEM, decoded) {
		t.Error("the certificate did not survive the PEM -> base64 -> PEM round trip")
	}
}

func TestDescribeMaskCountsCharactersNotBytes(t *testing.T) {
	t.Parallel()

	// The live mask is 10 runes but 30 bytes (U+2022 is three bytes). Reporting
	// bytes would be confusing in a diagnostic.
	got := DescribeMask("••••••••••")
	if got != "10 masked characters" {
		t.Errorf("DescribeMask = %q, want %q", got, "10 masked characters")
	}
}
