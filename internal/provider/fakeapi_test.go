package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wifiwithoutwalls/terraform-provider-starlink/internal/client"
)

// liveKeyMask is exactly what the live API returns in place of the private key
// on a router config read: ten U+2022 BULLET characters. Reproducing it here is
// the point of this fake. It is the behaviour that breaks a naive provider, and
// no amount of unit testing proves the full plan/apply/refresh cycle survives it.
const liveKeyMask = "••••••••••"

// fakeAPI is an in-memory Starlink Enterprise API good enough to drive real
// Terraform through terraform-plugin-testing. It exists so the highest-risk
// behaviours (masked key read-back, for_each composition, import of an existing
// config, cert and domain moving in one call) are verified end to end without
// credentials and without touching a live fleet.
type fakeAPI struct {
	*httptest.Server

	mu sync.Mutex
	// configs holds the stored routerConfigJson keyed by config id.
	configs map[string]*fakeConfig
	// content holds uploaded local content keyed by file content id.
	content map[string][]byte
	// assignments maps router id -> config id.
	assignments map[string]string
	// terminals is the fleet the user_terminals data source returns.
	terminals []fakeTerminal

	nextConfig int
	nextFile   int

	// Recorded for assertions.
	configPuts   []recordedPut
	rejectedKeys []string
}

type fakeConfig struct {
	ConfigID string
	Nickname string
	Body     map[string]any
}

type fakeTerminal struct {
	DeviceID string
	Routers  []string
}

// recordedPut captures what a single config write contained, so a test can
// assert that a certificate and a hostname change travelled together.
type recordedPut struct {
	ConfigID   string
	DomainName string
	CertSHA    string
	HasKey     bool
}

func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()

	f := &fakeAPI{
		configs:     map[string]*fakeConfig{},
		content:     map[string][]byte{},
		assignments: map[string]string{},
		terminals: []fakeTerminal{
			{DeviceID: "ut-1", Routers: []string{"r-1"}},
			{DeviceID: "ut-2", Routers: []string{"r-2"}},
		},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.route))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAPI) route(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	switch {
	case path == "/token":
		f.writeRaw(w, `{"access_token":"fake-token","expires_in":900}`)

	case path == "/public/v2/routers/configs" && r.Method == http.MethodGet:
		f.listConfigs(w)

	case path == "/public/v2/routers/configs" && r.Method == http.MethodPost:
		f.createConfig(w, r)

	case path == "/public/v2/routers/configs/assign":
		f.assign(w, r)

	case strings.HasPrefix(path, "/public/v2/routers/configs/") && r.Method == http.MethodGet:
		f.getConfig(w, strings.TrimPrefix(path, "/public/v2/routers/configs/"))

	case strings.HasPrefix(path, "/public/v2/routers/configs/") && r.Method == http.MethodPut:
		f.putConfig(w, r, strings.TrimPrefix(path, "/public/v2/routers/configs/"))

	case path == "/public/v2/routers/local-content":
		f.uploadContent(w, r)

	case path == "/public/v2/user-terminals":
		f.listTerminals(w)

	case path == "/public/v2/service-lines":
		f.listServiceLines(w)

	default:
		f.writeEnvelopeError(w, http.StatusNotFound, "no such endpoint: "+path)
	}
}

// ---------------------------------------------------------------------------
// Envelope helpers: every non-telemetry response is the ServiceResponse shape.
// ---------------------------------------------------------------------------

func (f *fakeAPI) writeRaw(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func (f *fakeAPI) writeContent(w http.ResponseWriter, content any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"errors": []any{}, "warnings": []any{}, "information": []any{},
		"isValid": true, "content": content,
	})
}

func (f *fakeAPI) writeEnvelopeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"errors": []string{message}, "isValid": false, "content": nil,
	})
}

// ---------------------------------------------------------------------------
// Router configs
// ---------------------------------------------------------------------------

// maskSecrets reproduces the live read behaviour: the private key comes back as
// a fixed run of bullet characters, never as real material. The certificate is
// returned for real.
func maskSecrets(body map[string]any) map[string]any {
	encoded, err := json.Marshal(body)
	if err != nil {
		return body
	}
	var copied map[string]any
	if err := json.Unmarshal(encoded, &copied); err != nil {
		return body
	}

	httpServer, ok := copied["httpServer"].(map[string]any)
	if !ok {
		return copied
	}
	tls, ok := httpServer["tls"].(map[string]any)
	if !ok {
		return copied
	}
	if _, hasKey := tls["key"]; hasKey {
		tls["key"] = liveKeyMask
	}
	return copied
}

func (f *fakeAPI) getConfig(w http.ResponseWriter, configID string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	cfg, ok := f.configs[configID]
	if !ok {
		f.writeEnvelopeError(w, http.StatusNotFound, "unknown config "+configID)
		return
	}
	encoded, _ := json.Marshal(maskSecrets(cfg.Body))
	f.writeContent(w, map[string]any{
		"configId":         cfg.ConfigID,
		"nickname":         cfg.Nickname,
		"routerConfigJson": string(encoded),
	})
}

func (f *fakeAPI) listConfigs(w http.ResponseWriter) {
	f.mu.Lock()
	defer f.mu.Unlock()

	results := []any{}
	for _, cfg := range f.configs {
		encoded, _ := json.Marshal(maskSecrets(cfg.Body))
		results = append(results, map[string]any{
			"configId": cfg.ConfigID, "nickname": cfg.Nickname, "routerConfigJson": string(encoded),
		})
	}
	f.writeContent(w, map[string]any{"results": results, "isLastPage": true})
}

func (f *fakeAPI) createConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Nickname         string `json:"nickname"`
		RouterConfigJSON string `json:"routerConfigJson"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.writeEnvelopeError(w, http.StatusBadRequest, "bad body")
		return
	}
	body, err := f.parseAndValidate(req.RouterConfigJSON)
	if err != nil {
		f.writeEnvelopeError(w, http.StatusBadRequest, err.Error())
		return
	}

	f.mu.Lock()
	f.nextConfig++
	id := fmt.Sprintf("DVC_CFG-DF-fake-%04d", f.nextConfig)
	f.configs[id] = &fakeConfig{ConfigID: id, Nickname: req.Nickname, Body: body}
	f.mu.Unlock()

	f.writeContent(w, map[string]any{"configId": id})
}

func (f *fakeAPI) putConfig(w http.ResponseWriter, r *http.Request, configID string) {
	var req struct {
		ConfigID         string `json:"configId"`
		Nickname         string `json:"nickname"`
		RouterConfigJSON string `json:"routerConfigJson"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.writeEnvelopeError(w, http.StatusBadRequest, "bad body")
		return
	}
	body, err := f.parseAndValidate(req.RouterConfigJSON)
	if err != nil {
		f.writeEnvelopeError(w, http.StatusBadRequest, err.Error())
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.configs[configID]; !ok {
		f.writeEnvelopeError(w, http.StatusNotFound, "unknown config "+configID)
		return
	}
	f.configs[configID] = &fakeConfig{ConfigID: configID, Nickname: req.Nickname, Body: body}
	f.configPuts = append(f.configPuts, describePut(configID, body))

	f.writeContent(w, nil)
}

// parseAndValidate is where the fake enforces the rule that matters: a masked
// key must never arrive on a write. If the provider ever regresses and echoes
// the read-back mask, this fails loudly instead of silently "succeeding" the
// way the real API would while destroying the key on every router.
func (f *fakeAPI) parseAndValidate(raw string) (map[string]any, error) {
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return nil, fmt.Errorf("routerConfigJson did not parse: %w", err)
	}

	httpServer, ok := body["httpServer"].(map[string]any)
	if !ok {
		return body, nil
	}
	tls, ok := httpServer["tls"].(map[string]any)
	if !ok {
		return body, nil
	}
	for _, field := range []string{"key", "cert"} {
		value, _ := tls[field].(string)
		if value == "" {
			continue
		}
		// The wire form is base64 PEM; a mask arriving here is the bug.
		if client.IsMasked(value) {
			f.mu.Lock()
			f.rejectedKeys = append(f.rejectedKeys, field)
			f.mu.Unlock()
			return nil, fmt.Errorf("masked %s was written back to the router config", field)
		}
		if decoded, err := client.DecodePEM(value); err != nil || !strings.Contains(decoded, "-----BEGIN") {
			return nil, fmt.Errorf("tls.%s was not base64-encoded PEM", field)
		}
	}
	return body, nil
}

func describePut(configID string, body map[string]any) recordedPut {
	out := recordedPut{ConfigID: configID}
	httpServer, ok := body["httpServer"].(map[string]any)
	if !ok {
		return out
	}
	out.DomainName, _ = httpServer["domainName"].(string)
	tls, ok := httpServer["tls"].(map[string]any)
	if !ok {
		return out
	}
	cert, _ := tls["cert"].(string)
	out.CertSHA = cert
	_, out.HasKey = tls["key"]
	return out
}

// seedConfig installs a pre-existing configuration, standing in for the two
// portal configs that already exist on the real account and must be adopted by
// import rather than recreated.
func (f *fakeAPI) seedConfig(configID, nickname, domain, certPEM, keyPEM string) {
	certB64, err := client.EncodePEM(certPEM)
	if err != nil {
		panic(err)
	}
	keyB64, err := client.EncodePEM(keyPEM)
	if err != nil {
		panic(err)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs[configID] = &fakeConfig{
		ConfigID: configID,
		Nickname: nickname,
		Body: map[string]any{
			"setupComplete":   true,
			"applyNetworks":   true,
			"applyHttpServer": true,
			"networks": []any{map[string]any{
				"landing":                fmt.Sprintf("https://%s", domain),
				"sandboxEnabled":         true,
				"sandboxDomainAllowList": []any{"example.com"},
				"basicServiceSets": []any{
					map[string]any{"ssid": "WiFiWithoutWalls.com", "band": "RF_2GHZ", "authOpen": map[string]any{}},
				},
			}},
			"httpServer": map[string]any{
				"domainName": domain,
				"tls":        map[string]any{"cert": certB64, "key": keyB64},
			},
		},
	}
}

func (f *fakeAPI) putCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.configPuts)
}

func (f *fakeAPI) putsSince(n int) []recordedPut {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n > len(f.configPuts) {
		return nil
	}
	out := make([]recordedPut, len(f.configPuts)-n)
	copy(out, f.configPuts[n:])
	return out
}

// ---------------------------------------------------------------------------
// Other endpoints
// ---------------------------------------------------------------------------

func (f *fakeAPI) assign(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ConfigID  string   `json:"configId"`
		RouterIDs []string `json:"routerIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		f.writeEnvelopeError(w, http.StatusBadRequest, "bad body")
		return
	}

	f.mu.Lock()
	for _, id := range req.RouterIDs {
		if req.ConfigID == "" {
			delete(f.assignments, id)
			continue
		}
		f.assignments[id] = req.ConfigID
	}
	f.mu.Unlock()

	f.writeContent(w, nil)
}

func (f *fakeAPI) uploadContent(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		f.writeEnvelopeError(w, http.StatusBadRequest, "not multipart")
		return
	}
	file, _, err := r.FormFile("File")
	if err != nil {
		// The field name must be exactly "File".
		f.writeEnvelopeError(w, http.StatusBadRequest, "missing File field")
		return
	}
	defer file.Close() //nolint:errcheck // test helper
	data, _ := io.ReadAll(file)

	f.mu.Lock()
	f.nextFile++
	id := fmt.Sprintf("fc-fake-%04d", f.nextFile)
	f.content[id] = data
	f.mu.Unlock()

	f.writeContent(w, map[string]any{
		"fileContentId":   id,
		"fileContentHash": client.LocalContentHash(data),
	})
}

func (f *fakeAPI) listTerminals(w http.ResponseWriter) {
	f.mu.Lock()
	defer f.mu.Unlock()

	results := []any{}
	for _, terminal := range f.terminals {
		routers := []any{}
		for _, routerID := range terminal.Routers {
			entry := map[string]any{"routerId": routerID, "nickname": nil}
			if configID, ok := f.assignments[routerID]; ok {
				entry["configId"] = configID
			} else {
				entry["configId"] = nil
			}
			routers = append(routers, entry)
		}
		results = append(results, map[string]any{
			"userTerminalId": terminal.DeviceID, "nickname": nil,
			"serviceLineNumber": nil, "routers": routers,
		})
	}
	f.writeContent(w, map[string]any{"results": results, "isLastPage": true})
}

func (f *fakeAPI) listServiceLines(w http.ResponseWriter) {
	f.writeContent(w, map[string]any{
		"results": []any{map[string]any{
			"serviceLineNumber": "SL-FAKE-1", "nickname": "Fake line",
			"productReferenceId": "prod-a", "optInProductId": nil,
			"active": true, "startDate": "2026-01-01", "endDate": nil,
		}},
		"isLastPage": true, "totalCount": 1,
	})
}

// useFakeAPI points the provider at the fake for the duration of a test.
func useFakeAPI(t *testing.T, f *fakeAPI) {
	t.Helper()
	t.Setenv(envClientID, "fake-id")
	t.Setenv(envClientSecret, "fake-secret")
	t.Setenv(envBaseURL, f.URL)
	t.Setenv(envTokenURL, f.URL+"/token")
	t.Setenv(envTelemetryURL, f.URL+"/telemetry")
}
