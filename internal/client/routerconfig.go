package client

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strings"
)

// MaskRune is the character Starlink substitutes for secret material when a
// router config is read back. A config read returns the TLS private key as a
// run of these, and writing that run back would replace a working key with
// literal bullet characters. Every read path in this package therefore checks
// IsMasked before trusting a secret-bearing string.
const MaskRune = '•' // •

// IsMasked reports whether s is a Starlink secret mask rather than real data:
// a non-empty string made up entirely of bullet characters (with optional
// surrounding whitespace).
func IsMasked(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	for _, r := range trimmed {
		if r != MaskRune {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// routerConfigJson document model
// ---------------------------------------------------------------------------

// managedDocumentKeys are the top-level routerConfigJson keys this provider
// models with first-class schema attributes. Every other key round-trips
// untouched through RouterConfigDocument.Additional, which is what keeps the
// large family of `apply*` flags from being silently dropped by an update.
var managedDocumentKeys = map[string]bool{
	"networks":   true,
	"httpServer": true,
}

// RouterConfigDocument is the parsed contents of the `routerConfigJson`
// string field. Unknown top-level keys are preserved in Additional.
type RouterConfigDocument struct {
	Networks   []Network                  `json:"networks,omitempty"`
	HTTPServer *HTTPServer                `json:"httpServer,omitempty"`
	Additional map[string]json.RawMessage `json:"-"`
}

// Network is one wireless network within a router config. Sandboxing is a
// per-network property: a sandboxed client can reach only the hosts in
// SandboxDomainAllowList (in practice, the captive portal and payments).
type Network struct {
	BasicServiceSets       []BasicServiceSet `json:"basicServiceSets,omitempty"`
	Landing                string            `json:"landing,omitempty"`
	SandboxEnabled         *bool             `json:"sandboxEnabled,omitempty"`
	SandboxID              *int64            `json:"sandboxId,omitempty"`
	SandboxDomainAllowList []string          `json:"sandboxDomainAllowList,omitempty"`
	DNSStaticEntries       []DNSStaticEntry  `json:"dnsStaticEntries,omitempty"`
}

// BasicServiceSet is one SSID on one band. Only the open-auth shape
// (`authOpen: {}`) has been verified against the live API; AuthRaw carries any
// other auth object through unchanged rather than guessing at its schema.
type BasicServiceSet struct {
	SSID     string                     `json:"ssid,omitempty"`
	Band     string                     `json:"band,omitempty"`
	AuthOpen *struct{}                  `json:"authOpen,omitempty"`
	AuthRaw  map[string]json.RawMessage `json:"-"`
}

// DNSStaticEntry pins domains to fixed addresses at the router. Pointing the
// OS captive-portal probe hosts at the router is what makes the portal sheet
// pop automatically when a device joins.
type DNSStaticEntry struct {
	Domains   []string `json:"domains,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
}

// HTTPServer is the router's local HTTPS server: the captive portal itself.
type HTTPServer struct {
	DomainName                string   `json:"domainName,omitempty"`
	TLS                       *TLS     `json:"tls,omitempty"`
	FileContentID             string   `json:"fileContentId,omitempty"`
	FileContentHash           string   `json:"fileContentHash,omitempty"`
	AccessControlAllowOrigins []string `json:"accessControlAllowOrigins,omitempty"`
}

// TLS is the certificate material on the router's local HTTPS server. Both
// fields hold **base64-encoded PEM**, not raw PEM (verified against the live
// API; see tls.go). Use EncodePEM/DecodePEM rather than setting them directly.
//
// Key is write-only in practice. A config read returns it as a run of bullet
// characters, never the real key, so state must never be populated from a read
// and the mask must never be written back. IsMasked is the guard.
type TLS struct {
	Cert string `json:"cert,omitempty"`
	Key  string `json:"key,omitempty"`
}

// bssAlias avoids infinite recursion in BasicServiceSet's JSON methods.
type bssAlias BasicServiceSet

// UnmarshalJSON keeps any auth* object we do not model in AuthRaw.
func (b *BasicServiceSet) UnmarshalJSON(data []byte) error {
	var alias bssAlias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*b = BasicServiceSet(alias)

	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	delete(all, "ssid")
	delete(all, "band")
	delete(all, "authOpen")
	if len(all) > 0 {
		b.AuthRaw = all
	}
	return nil
}

// MarshalJSON folds AuthRaw back out alongside the modelled fields.
func (b BasicServiceSet) MarshalJSON() ([]byte, error) {
	return mergeMarshal(bssAlias(b), b.AuthRaw)
}

type documentAlias RouterConfigDocument

// UnmarshalJSON parses the modelled keys and stashes everything else in
// Additional so an update can write it back verbatim.
func (d *RouterConfigDocument) UnmarshalJSON(data []byte) error {
	var alias documentAlias
	if err := json.Unmarshal(data, &alias); err != nil {
		return err
	}
	*d = RouterConfigDocument(alias)

	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for k := range managedDocumentKeys {
		delete(all, k)
	}
	if len(all) > 0 {
		d.Additional = all
	}
	return nil
}

// MarshalJSON emits the modelled keys plus Additional.
func (d RouterConfigDocument) MarshalJSON() ([]byte, error) {
	return mergeMarshal(documentAlias(d), d.Additional)
}

// mergeMarshal marshals base, then overlays extra keys that base did not
// already produce, emitting a single object with deterministic key order.
func mergeMarshal(base any, extra map[string]json.RawMessage) ([]byte, error) {
	encoded, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 {
		return encoded, nil
	}
	merged := map[string]json.RawMessage{}
	if err := json.Unmarshal(encoded, &merged); err != nil {
		return nil, err
	}
	for k, v := range extra {
		if _, taken := merged[k]; !taken {
			merged[k] = v
		}
	}
	return marshalSorted(merged)
}

// marshalSorted writes an object with keys in sorted order. Go's encoding/json
// already sorts map keys, but going through this helper documents that the
// output must be byte-stable: the provider compares serialized config bodies.
func marshalSorted(m map[string]json.RawMessage) ([]byte, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		encodedKey, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		b.Write(encodedKey)
		b.WriteByte(':')
		b.Write(m[k])
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

// ---------------------------------------------------------------------------
// Router config API
// ---------------------------------------------------------------------------

// RouterConfig is one saved router configuration on the account.
type RouterConfig struct {
	ConfigID string
	Nickname string
	Document RouterConfigDocument
	// RawJSON is the routerConfigJson string exactly as the API returned it,
	// kept for diagnostics.
	RawJSON string
}

// wireRouterConfig is the on-the-wire shape; the config body travels as a
// JSON *string* nested inside the JSON response, not as a nested object.
type wireRouterConfig struct {
	ConfigID         string `json:"configId"`
	Nickname         string `json:"nickname"`
	RouterConfigJSON string `json:"routerConfigJson"`
}

func (w wireRouterConfig) decode() (*RouterConfig, error) {
	rc := &RouterConfig{
		ConfigID: w.ConfigID,
		Nickname: w.Nickname,
		RawJSON:  w.RouterConfigJSON,
	}
	if strings.TrimSpace(w.RouterConfigJSON) != "" {
		if err := json.Unmarshal([]byte(w.RouterConfigJSON), &rc.Document); err != nil {
			return nil, terminalErr(0, "starlink: router config %s has an unparseable routerConfigJson: %v", w.ConfigID, err)
		}
	}
	return rc, nil
}

// GetRouterConfig reads one config by id.
func (c *Client) GetRouterConfig(ctx context.Context, configID string) (*RouterConfig, error) {
	var wire wireRouterConfig
	err := c.callJSON(ctx, request{
		method: "GET",
		path:   "/public/v2/routers/configs/" + url.PathEscape(configID),
	}, &wire)
	if err != nil {
		return nil, err
	}
	if wire.ConfigID == "" {
		wire.ConfigID = configID
	}
	return wire.decode()
}

// ListRouterConfigs returns every saved config on the account.
func (c *Client) ListRouterConfigs(ctx context.Context) ([]*RouterConfig, error) {
	var page struct {
		Results []wireRouterConfig `json:"results"`
	}
	if err := c.callJSON(ctx, request{method: "GET", path: "/public/v2/routers/configs"}, &page); err != nil {
		return nil, err
	}
	out := make([]*RouterConfig, 0, len(page.Results))
	for _, w := range page.Results {
		decoded, err := w.decode()
		if err != nil {
			return nil, err
		}
		out = append(out, decoded)
	}
	return out, nil
}

// CreateRouterConfig saves a new config and returns its assigned id.
func (c *Client) CreateRouterConfig(ctx context.Context, nickname string, doc RouterConfigDocument) (*RouterConfig, error) {
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, terminalErr(0, "starlink: encoding router config failed: %v", err)
	}
	var wire wireRouterConfig
	err = c.callJSON(ctx, request{
		method: "POST",
		path:   "/public/v2/routers/configs",
		body: map[string]any{
			"nickname":         nickname,
			"routerConfigJson": string(body),
		},
	}, &wire)
	if err != nil {
		return nil, err
	}
	if wire.ConfigID == "" {
		return nil, terminalErr(0, "starlink: create router config returned no configId")
	}
	wire.RouterConfigJSON = string(body)
	wire.Nickname = nickname
	return wire.decode()
}

// UpdateRouterConfig overwrites an existing config.
//
// The caller is responsible for never placing a masked secret in doc: writing
// the bullet-character mask back would destroy the real TLS key held in
// Starlink's certificate library. UpdateRouterConfig refuses such a body
// rather than trusting the caller, because the failure is silent and only
// shows up as routers serving a broken portal.
func (c *Client) UpdateRouterConfig(ctx context.Context, configID, nickname string, doc RouterConfigDocument) (*RouterConfig, error) {
	if err := assertNoMaskedSecrets(doc); err != nil {
		return nil, err
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, terminalErr(0, "starlink: encoding router config failed: %v", err)
	}
	err = c.callJSON(ctx, request{
		method: "PUT",
		path:   "/public/v2/routers/configs/" + url.PathEscape(configID),
		body: map[string]any{
			"configId":         configID,
			"nickname":         nickname,
			"routerConfigJson": string(body),
		},
	}, nil)
	if err != nil {
		return nil, err
	}
	return &RouterConfig{
		ConfigID: configID,
		Nickname: nickname,
		Document: doc,
		RawJSON:  string(body),
	}, nil
}

// assertNoMaskedSecrets is the last line of defence against the masked-TLS
// footgun documented on the TLS type.
func assertNoMaskedSecrets(doc RouterConfigDocument) error {
	if doc.HTTPServer == nil || doc.HTTPServer.TLS == nil {
		return nil
	}
	if IsMasked(doc.HTTPServer.TLS.Key) {
		return terminalErr(0, "starlink: refusing to write a masked TLS private key back to the router config; "+
			"the API returns the key masked on read, and writing that mask back would replace the working "+
			"key with bullet characters on every router using this config. Omit the key to keep the one "+
			"Starlink already holds, or supply the real key")
	}
	if IsMasked(doc.HTTPServer.TLS.Cert) {
		return terminalErr(0, "starlink: refusing to write a masked TLS certificate back to the router config")
	}
	return nil
}

// AssignRouterConfig points routerIDs at configID. Passing an empty configID
// unassigns them: the API reads an absent configId as "none".
//
// The API applies this all-or-nothing, so a failure leaves every router on its
// previous config rather than assigning a subset.
func (c *Client) AssignRouterConfig(ctx context.Context, configID string, routerIDs []string) error {
	if len(routerIDs) == 0 {
		return nil
	}
	body := map[string]any{"routerIds": routerIDs}
	if configID != "" {
		body["configId"] = configID
	}
	return c.callJSON(ctx, request{
		method: "PUT",
		path:   "/public/v2/routers/configs/assign",
		body:   body,
	}, nil)
}

// TLSLibraryEntry is one certificate in the account's certificate library.
// The library exposes certificates only: the private key is never returned,
// which is consistent with the key being masked on a config read.
type TLSLibraryEntry struct {
	CertificateBase64PEM string `json:"certificateBase64Pem"`
	NotBefore            string `json:"notBefore"`
	NotAfter             string `json:"notAfter"`
}

// ListTLSCertificates reads the account's certificate library. This is a read
// path only; certificates reach a router through a router config, which is
// what this provider manages.
func (c *Client) ListTLSCertificates(ctx context.Context) ([]TLSLibraryEntry, error) {
	var body struct {
		Results []TLSLibraryEntry `json:"results"`
	}
	if err := c.callJSON(ctx, request{method: "GET", path: "/public/v2/routers/configs/tls"}, &body); err != nil {
		return nil, err
	}
	return body.Results, nil
}
