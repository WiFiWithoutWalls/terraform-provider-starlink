package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework-jsontypes/jsontypes"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

func tfStrings(in ...string) []types.String {
	out := make([]types.String, 0, len(in))
	for _, s := range in {
		out = append(out, types.StringValue(s))
	}
	return out
}

// portalModel mirrors the real captive-portal configuration this provider
// exists to manage, so the mapping is exercised against the shape actually in
// production rather than a toy.
func portalModel() routerConfigModel {
	return routerConfigModel{
		Nickname: types.StringValue("WoW Portal (beta)"),
		Networks: []networkModel{{
			Landing:        types.StringValue("https://portal.wifiwithoutwalls.com"),
			SandboxEnabled: types.BoolValue(true),
			SandboxID:      types.Int64Value(1),
			SandboxDomainAllowList: tfStrings(
				"beta.wifiwithoutwalls.com",
				"wifiwithoutwalls.com",
				"js.stripe.com",
				"api.stripe.com",
			),
			BasicServiceSets: []bssModel{
				{SSID: types.StringValue("WiFiWithoutWalls.com"), Band: types.StringValue("RF_2GHZ"), AuthOpen: types.BoolValue(true)},
				{SSID: types.StringValue("WiFiWithoutWalls.com"), Band: types.StringValue("RF_5GHZ"), AuthOpen: types.BoolValue(true)},
			},
			DNSStaticEntries: []dnsStaticEntryModel{{
				Domains:   tfStrings("captive.apple.com", "connectivitycheck.gstatic.com"),
				Addresses: tfStrings("192.168.1.1"),
			}},
		}},
		HTTPServer: &httpServerModel{
			DomainName:                types.StringValue("portal.wifiwithoutwalls.com"),
			TLSCert:                   types.StringValue(testCertPEM),
			TLSKey:                    types.StringValue(testKeyPEM),
			FileContentID:             types.StringValue("fc-123"),
			FileContentHash:           types.StringValue("hash-123"),
			AccessControlAllowOrigins: tfStrings("https://beta.wifiwithoutwalls.com"),
		},
		AdditionalConfigJSON: jsontypes.NewNormalizedValue(
			`{"setupComplete":true,"applyNetworks":true,"applyHttpServer":true}`),
	}
}

func TestToDocumentMapsThePortalConfig(t *testing.T) {
	t.Parallel()

	var diags diag.Diagnostics
	doc, ok := toDocument(portalModel(), &diags)
	if !ok || diags.HasError() {
		t.Fatalf("toDocument failed: %v", diags)
	}

	if len(doc.Networks) != 1 {
		t.Fatalf("got %d networks, want 1", len(doc.Networks))
	}
	n := doc.Networks[0]
	if n.SandboxEnabled == nil || !*n.SandboxEnabled {
		t.Error("sandboxEnabled did not map through as true")
	}
	if n.SandboxID == nil || *n.SandboxID != 1 {
		t.Errorf("sandboxId = %v, want 1", n.SandboxID)
	}
	if len(n.SandboxDomainAllowList) != 4 {
		t.Errorf("allow list has %d entries, want 4", len(n.SandboxDomainAllowList))
	}
	if len(n.BasicServiceSets) != 2 {
		t.Fatalf("got %d basic service sets, want 2", len(n.BasicServiceSets))
	}
	// Open auth is an empty object on the wire, not a boolean.
	if n.BasicServiceSets[0].AuthOpen == nil {
		t.Error("auth_open=true did not produce an authOpen object")
	}
	if len(n.DNSStaticEntries) != 1 || len(n.DNSStaticEntries[0].Domains) != 2 {
		t.Errorf("dns static entries did not map through: %+v", n.DNSStaticEntries)
	}

	if doc.HTTPServer == nil {
		t.Fatal("httpServer was not mapped")
	}
	if doc.HTTPServer.TLS == nil {
		t.Fatal("tls did not map through")
	}
	// PEM goes in, base64-encoded PEM goes on the wire: callers never pre-encode.
	if strings.Contains(doc.HTTPServer.TLS.Cert, "-----BEGIN") {
		t.Error("tls.cert was sent as raw PEM; the API expects base64-encoded PEM")
	}
	decodedCert, err := client.DecodePEM(doc.HTTPServer.TLS.Cert)
	if err != nil {
		t.Fatalf("decoding the encoded cert: %v", err)
	}
	if !client.PEMEqual(decodedCert, testCertPEM) {
		t.Error("the certificate did not survive PEM -> base64 -> PEM")
	}
	// The key travels in the SAME body as the certificate and domain name, so a
	// hostname rename moves everything in one PUT.
	if doc.HTTPServer.TLS.Key == "" {
		t.Fatal("tls.key was not sent; cert and key must travel together")
	}
	decodedKey, err := client.DecodePEM(doc.HTTPServer.TLS.Key)
	if err != nil {
		t.Fatalf("decoding the encoded key: %v", err)
	}
	if !client.PEMEqual(decodedKey, testKeyPEM) {
		t.Error("the private key did not survive PEM -> base64 -> PEM")
	}

	// The apply* flags must survive into the document body.
	for _, key := range []string{"setupComplete", "applyNetworks", "applyHttpServer"} {
		if _, ok := doc.Additional[key]; !ok {
			t.Errorf("additional_config_json lost %q", key)
		}
	}

	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, want := range []string{`"networks"`, `"httpServer"`, `"setupComplete"`, `"applyNetworks"`} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("serialized config body is missing %s: %s", want, encoded)
		}
	}
}

func TestToDocumentAuthOpenFalseOmitsAuthObject(t *testing.T) {
	t.Parallel()

	model := routerConfigModel{
		Networks: []networkModel{{
			BasicServiceSets: []bssModel{{
				SSID:     types.StringValue("Private"),
				Band:     types.StringValue("RF_5GHZ"),
				AuthOpen: types.BoolValue(false),
			}},
		}},
	}
	var diags diag.Diagnostics
	doc, ok := toDocument(model, &diags)
	if !ok || diags.HasError() {
		t.Fatalf("toDocument failed: %v", diags)
	}
	if doc.Networks[0].BasicServiceSets[0].AuthOpen != nil {
		t.Error("auth_open=false still produced an authOpen object")
	}
}

// The masked TLS read-back is the documented live footgun. A masked value must
// never make it into a write.
func TestToDocumentRejectsMaskedKey(t *testing.T) {
	t.Parallel()

	model := portalModel()
	model.HTTPServer.TLSKey = types.StringValue("••••••••••")

	var diags diag.Diagnostics
	_, ok := toDocument(model, &diags)
	if ok {
		t.Fatal("toDocument accepted a masked certificate")
	}
	if !diags.HasError() {
		t.Fatal("expected a diagnostic for the masked certificate")
	}
	if !strings.Contains(diags.Errors()[0].Detail()+diags.Errors()[0].Summary(), "mask") {
		t.Errorf("diagnostic did not explain the masking problem: %v", diags.Errors()[0])
	}
}

func TestToDocumentRejectsInvalidAdditionalJSON(t *testing.T) {
	t.Parallel()

	model := portalModel()
	model.AdditionalConfigJSON = jsontypes.NewNormalizedValue(`["not","an","object"]`)

	var diags diag.Diagnostics
	if _, ok := toDocument(model, &diags); ok {
		t.Fatal("toDocument accepted a non-object additional_config_json")
	}
	if !diags.HasError() {
		t.Fatal("expected a diagnostic for a non-object additional_config_json")
	}
}

// The key read-back is ten bullet characters. It must never reach state: doing
// so would lose the real key AND plan to write bullets to the fleet next apply.
func TestFromDocumentNeverStoresTheMaskedKey(t *testing.T) {
	t.Parallel()

	prior := portalModel()
	realKey := prior.HTTPServer.TLSKey.ValueString()

	readBack := &client.RouterConfig{
		ConfigID: "cfg-1",
		Nickname: "WoW Portal (beta)",
		Document: client.RouterConfigDocument{
			HTTPServer: &client.HTTPServer{
				DomainName: "portal.wifiwithoutwalls.com",
				// Exactly what the live API returns: ten U+2022 characters.
				TLS: &client.TLS{Cert: mustEncodePEM(testCertPEM), Key: "\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022\u2022"},
			},
		},
	}

	var diags diag.Diagnostics
	got := fromDocument(readBack, &prior, &diags)
	if diags.HasError() {
		t.Fatalf("fromDocument: %v", diags)
	}
	if got.HTTPServer.TLSKey.ValueString() != realKey {
		t.Error("the configured private key was not preserved across a read")
	}
	if client.IsMasked(got.HTTPServer.TLSKey.ValueString()) {
		t.Fatal("the mask entered state; the next apply would write bullet characters to the fleet")
	}
}

// The certificate comes back re-encoded. Comparing the decoded PEM keeps the
// practitioner's own formatting, so a cosmetic difference is not a fleet-wide
// config rewrite.
func TestFromDocumentKeepsConfiguredCertWhenSemanticallyEqual(t *testing.T) {
	t.Parallel()

	prior := portalModel()
	// Same certificate, deliberately different formatting.
	reformatted := strings.ReplaceAll(testCertPEM, "\n", "\r\n")

	readBack := &client.RouterConfig{
		ConfigID: "cfg-1",
		Document: client.RouterConfigDocument{
			HTTPServer: &client.HTTPServer{TLS: &client.TLS{Cert: mustEncodePEM(reformatted)}},
		},
	}

	var diags diag.Diagnostics
	got := fromDocument(readBack, &prior, &diags)
	if got.HTTPServer.TLSCert.ValueString() != testCertPEM {
		t.Error("a re-encoded but identical certificate changed state, which would plan a needless fleet rewrite")
	}
}

// A genuinely different certificate is real drift and must be recorded.
func TestFromDocumentAdoptsRotatedCert(t *testing.T) {
	t.Parallel()

	prior := portalModel()
	readBack := &client.RouterConfig{
		ConfigID: "cfg-1",
		Document: client.RouterConfigDocument{
			HTTPServer: &client.HTTPServer{TLS: &client.TLS{Cert: mustEncodePEM(testOtherCertPEM)}},
		},
	}

	var diags diag.Diagnostics
	got := fromDocument(readBack, &prior, &diags)
	if !client.PEMEqual(got.HTTPServer.TLSCert.ValueString(), testOtherCertPEM) {
		t.Error("a certificate rotated outside Terraform was not detected as drift")
	}
}

func TestFromDocumentKeepsPriorCertWhenAbsent(t *testing.T) {
	t.Parallel()

	prior := portalModel()
	readBack := &client.RouterConfig{
		ConfigID: "cfg-1",
		Document: client.RouterConfigDocument{
			HTTPServer: &client.HTTPServer{DomainName: "portal.wifiwithoutwalls.com"},
		},
	}

	var diags diag.Diagnostics
	got := fromDocument(readBack, &prior, &diags)
	if got.HTTPServer.TLSCert.ValueString() != testCertPEM {
		t.Error("the configured certificate was blanked when the API omitted it")
	}
}

func mustEncodePEM(p string) string {
	encoded, err := client.EncodePEM(p)
	if err != nil {
		panic(err)
	}
	return encoded
}

// Round-tripping the full portal config through the document and back must not
// lose anything, which is what keeps plans quiet.
func TestModelDocumentRoundTrip(t *testing.T) {
	t.Parallel()

	original := portalModel()
	var diags diag.Diagnostics
	doc, ok := toDocument(original, &diags)
	if !ok || diags.HasError() {
		t.Fatalf("toDocument: %v", diags)
	}

	rc := &client.RouterConfig{ConfigID: "cfg-1", Nickname: original.Nickname.ValueString(), Document: doc}
	got := fromDocument(rc, &original, &diags)
	if diags.HasError() {
		t.Fatalf("fromDocument: %v", diags)
	}

	if got.Nickname != original.Nickname {
		t.Errorf("nickname = %v, want %v", got.Nickname, original.Nickname)
	}
	if len(got.Networks) != 1 {
		t.Fatalf("got %d networks, want 1", len(got.Networks))
	}
	gotNet, wantNet := got.Networks[0], original.Networks[0]
	if gotNet.Landing != wantNet.Landing {
		t.Errorf("landing = %v, want %v", gotNet.Landing, wantNet.Landing)
	}
	if gotNet.SandboxEnabled != wantNet.SandboxEnabled {
		t.Errorf("sandbox_enabled = %v, want %v", gotNet.SandboxEnabled, wantNet.SandboxEnabled)
	}
	if gotNet.SandboxID != wantNet.SandboxID {
		t.Errorf("sandbox_id = %v, want %v", gotNet.SandboxID, wantNet.SandboxID)
	}
	if len(gotNet.SandboxDomainAllowList) != len(wantNet.SandboxDomainAllowList) {
		t.Errorf("allow list length = %d, want %d",
			len(gotNet.SandboxDomainAllowList), len(wantNet.SandboxDomainAllowList))
	}
	if len(gotNet.BasicServiceSets) != 2 {
		t.Fatalf("got %d basic service sets, want 2", len(gotNet.BasicServiceSets))
	}
	for i, bss := range gotNet.BasicServiceSets {
		if bss.SSID != wantNet.BasicServiceSets[i].SSID || bss.Band != wantNet.BasicServiceSets[i].Band {
			t.Errorf("bss[%d] = %v/%v, want %v/%v", i, bss.SSID, bss.Band,
				wantNet.BasicServiceSets[i].SSID, wantNet.BasicServiceSets[i].Band)
		}
		if !bss.AuthOpen.ValueBool() {
			t.Errorf("bss[%d] auth_open did not round-trip as true", i)
		}
	}

	if !client.PEMEqual(got.HTTPServer.TLSCert.ValueString(), testCertPEM) {
		t.Error("the certificate did not survive the round trip")
	}
	if got.HTTPServer.DomainName != original.HTTPServer.DomainName {
		t.Errorf("domain_name = %v, want %v", got.HTTPServer.DomainName, original.HTTPServer.DomainName)
	}
	if got.HTTPServer.FileContentID != original.HTTPServer.FileContentID {
		t.Errorf("file_content_id = %v, want %v", got.HTTPServer.FileContentID, original.HTTPServer.FileContentID)
	}

	// Semantic JSON equality: key order must not create a diff.
	if got.AdditionalConfigJSON.IsNull() {
		t.Fatal("additional_config_json was lost in the round trip")
	}
	equal, d := got.AdditionalConfigJSON.StringSemanticEquals(t.Context(), original.AdditionalConfigJSON)
	if d.HasError() {
		t.Fatalf("semantic comparison: %v", d)
	}
	if !equal {
		t.Errorf("additional_config_json = %s, want semantically equal to %s",
			got.AdditionalConfigJSON.ValueString(), original.AdditionalConfigJSON.ValueString())
	}
}

func TestAdditionalFromDocumentIsNullWhenEmpty(t *testing.T) {
	t.Parallel()

	var diags diag.Diagnostics
	got := additionalFromDocument(client.RouterConfigDocument{}, &diags)
	if !got.IsNull() {
		t.Errorf("additional_config_json = %v, want null when there are no extra keys", got)
	}
}
