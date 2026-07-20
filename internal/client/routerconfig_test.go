package client

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestIsMasked(t *testing.T) {
	t.Parallel()

	masked := []string{
		"••••",
		"••••••••••••••••",
		"  ••••  ",
	}
	for _, s := range masked {
		if !IsMasked(s) {
			t.Errorf("IsMasked(%q) = false, want true", s)
		}
	}

	notMasked := []string{
		"",
		"   ",
		"LS0tLS1CRUdJTiBDRVJUSUZJQ0FURS0tLS0t",
		"••••abc",
		"abc",
	}
	for _, s := range notMasked {
		if IsMasked(s) {
			t.Errorf("IsMasked(%q) = true, want false", s)
		}
	}
}

// The masked read-back is the live footgun: Starlink returns the TLS private
// key as bullet characters, and writing that string back replaces a working
// key with literal bullets on every router serving the portal.
func TestUpdateRouterConfigRefusesMaskedSecrets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tls  TLS
	}{
		{"masked private key", TLS{Cert: "cmVhbC1jZXJ0", Key: "••••••••••"}},
		{"masked certificate", TLS{Cert: "••••••••••"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				t.Error("a masked secret reached the API; it must be rejected client-side")
				writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":null}`)
			})

			doc := RouterConfigDocument{
				HTTPServer: &HTTPServer{DomainName: "portal.example.com", TLS: &tc.tls},
			}
			_, err := c.UpdateRouterConfig(context.Background(), "cfg-1", "portal", doc)
			if err == nil {
				t.Fatal("expected an error for a masked secret")
			}
			if !strings.Contains(err.Error(), "masked") {
				t.Errorf("error = %q, want it to name the masking problem", err.Error())
			}
			if ts.apiCalls.Load() != 0 {
				t.Errorf("api called %d times, want 0", ts.apiCalls.Load())
			}
		})
	}
}

func TestUpdateRouterConfigSendsCertOnly(t *testing.T) {
	t.Parallel()

	var sent map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		decodeJSONBody(t, r, &sent)
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":null}`)
	})

	doc := RouterConfigDocument{
		HTTPServer: &HTTPServer{
			DomainName: "portal.wifiwithoutwalls.com",
			TLS:        &TLS{Cert: "base64-pem"},
		},
	}
	if _, err := c.UpdateRouterConfig(context.Background(), "cfg-1", "WoW Portal", doc); err != nil {
		t.Fatalf("UpdateRouterConfig: %v", err)
	}

	// The config body travels as a JSON *string* nested in the request.
	raw, ok := sent["routerConfigJson"].(string)
	if !ok {
		t.Fatalf("routerConfigJson was not a string: %v", sent)
	}
	var doc2 map[string]any
	if err := json.Unmarshal([]byte(raw), &doc2); err != nil {
		t.Fatalf("routerConfigJson did not parse: %v", err)
	}
	httpServer, _ := doc2["httpServer"].(map[string]any)
	tls, _ := httpServer["tls"].(map[string]any)
	if tls["cert"] != "base64-pem" {
		t.Errorf("tls.cert = %v, want base64-pem", tls["cert"])
	}
	// Omitting the key leaves the one Starlink already holds in place.
	if _, present := tls["key"]; present {
		t.Error("a key was sent when none was configured")
	}
}

// An update must not silently drop the large family of apply* flags it does
// not model. Losing them would push a config to the fleet that stops applying
// half its own settings.
func TestRouterConfigDocumentPreservesUnknownKeys(t *testing.T) {
	t.Parallel()

	original := `{
		"setupComplete": true,
		"applyNetworks": true,
		"applyHttpServer": true,
		"applyPinCountryCode": true,
		"someFutureFlag": {"nested": [1,2,3]},
		"networks": [{"landing":"https://portal.example.com","sandboxEnabled":true}],
		"httpServer": {"domainName":"portal.example.com"}
	}`

	var doc RouterConfigDocument
	if err := json.Unmarshal([]byte(original), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if len(doc.Networks) != 1 {
		t.Fatalf("got %d networks, want 1", len(doc.Networks))
	}
	if doc.Networks[0].SandboxEnabled == nil || !*doc.Networks[0].SandboxEnabled {
		t.Error("sandboxEnabled did not round-trip as true")
	}
	if doc.HTTPServer == nil || doc.HTTPServer.DomainName != "portal.example.com" {
		t.Errorf("httpServer.domainName did not round-trip: %+v", doc.HTTPServer)
	}

	// Every unmodelled top-level key must survive in Additional.
	for _, key := range []string{"setupComplete", "applyNetworks", "applyHttpServer", "applyPinCountryCode", "someFutureFlag"} {
		if _, ok := doc.Additional[key]; !ok {
			t.Errorf("Additional lost %q", key)
		}
	}

	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got, want map[string]any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if err := json.Unmarshal([]byte(original), &want); err != nil {
		t.Fatalf("parse original: %v", err)
	}
	for key, wantVal := range want {
		gotVal, ok := got[key]
		if !ok {
			t.Errorf("round trip dropped %q", key)
			continue
		}
		if !jsonEqual(gotVal, wantVal) {
			t.Errorf("round trip changed %q: got %v, want %v", key, gotVal, wantVal)
		}
	}
}

func TestBasicServiceSetPreservesUnknownAuth(t *testing.T) {
	t.Parallel()

	// Only authOpen is verified against the live API. Any other auth shape
	// must survive untouched rather than being guessed at or dropped.
	original := `{"ssid":"Private","band":"RF_5GHZ","authSomethingElse":{"passphrase":"x"}}`
	var bss BasicServiceSet
	if err := json.Unmarshal([]byte(original), &bss); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if bss.SSID != "Private" || bss.Band != "RF_5GHZ" {
		t.Errorf("modelled fields wrong: %+v", bss)
	}
	if _, ok := bss.AuthRaw["authSomethingElse"]; !ok {
		t.Fatalf("AuthRaw lost the unknown auth object: %v", bss.AuthRaw)
	}

	encoded, err := json.Marshal(bss)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(encoded), "authSomethingElse") {
		t.Errorf("round trip dropped the unknown auth object: %s", encoded)
	}
}

func TestBasicServiceSetOpenAuth(t *testing.T) {
	t.Parallel()

	bss := BasicServiceSet{SSID: "WiFiWithoutWalls.com", Band: "RF_2GHZ", AuthOpen: &struct{}{}}
	encoded, err := json.Marshal(bss)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// The live portal config uses exactly this shape: an empty authOpen object.
	if !strings.Contains(string(encoded), `"authOpen":{}`) {
		t.Errorf("open auth encoded as %s, want an empty authOpen object", encoded)
	}
}

func TestAssignRouterConfigOmitsConfigIDToUnassign(t *testing.T) {
	t.Parallel()

	var sent map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		decodeJSONBody(t, r, &sent)
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":null}`)
	})

	if err := c.AssignRouterConfig(context.Background(), "", []string{"r-1", "r-2"}); err != nil {
		t.Fatalf("AssignRouterConfig: %v", err)
	}
	// The API reads an ABSENT configId as "none"; sending an empty string
	// would be a different request entirely.
	if _, present := sent["configId"]; present {
		t.Errorf("configId was sent for an unassign: %v", sent)
	}
	ids, _ := sent["routerIds"].([]any)
	if len(ids) != 2 {
		t.Errorf("routerIds = %v, want 2 entries", ids)
	}
}

func TestAssignRouterConfigWithEmptyRouterListIsNoop(t *testing.T) {
	t.Parallel()

	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("assign called the API with no routers")
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true}`)
	})

	if err := c.AssignRouterConfig(context.Background(), "cfg-1", nil); err != nil {
		t.Fatalf("AssignRouterConfig: %v", err)
	}
	if ts.apiCalls.Load() != 0 {
		t.Errorf("api called %d times, want 0", ts.apiCalls.Load())
	}
}

func TestCreateRouterConfigRequiresConfigID(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{}}`)
	})

	_, err := c.CreateRouterConfig(context.Background(), "portal", RouterConfigDocument{})
	if err == nil {
		t.Fatal("expected an error when the create response carries no configId")
	}
	if !strings.Contains(err.Error(), "configId") {
		t.Errorf("error = %q, want it to name the missing configId", err.Error())
	}
}

func TestGetRouterConfigSurfacesUnparseableConfigJSON(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK,
			`{"errors":[],"isValid":true,"content":{"configId":"cfg-1","routerConfigJson":"{not json"}}`)
	})

	_, err := c.GetRouterConfig(context.Background(), "cfg-1")
	if err == nil {
		t.Fatal("expected an error for an unparseable routerConfigJson")
	}
	if !strings.Contains(err.Error(), "routerConfigJson") {
		t.Errorf("error = %q, want it to name routerConfigJson", err.Error())
	}
}

func jsonEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(ab) == string(bb)
}
