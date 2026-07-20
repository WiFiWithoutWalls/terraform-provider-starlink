// Package client is a Go client for the Starlink Enterprise v2 API, carrying
// the behaviours that were verified against the live API rather than inferred
// from documentation:
//
//   - Auth is an OAuth2 client-credentials form POST against a token host that
//     is NOT the management host. Tokens last about 15 minutes.
//   - Every non-telemetry response is a ServiceResponse envelope
//     {errors, warnings, information, isValid, content}. `isValid: false` or a
//     non-empty `errors` array is a FAILURE even on HTTP 200. The real payload
//     is under `content` and must be unwrapped.
//   - Telemetry is a different host, a different path, and a different shape:
//     columnar (data.columnNamesByDeviceType + data.values), not the envelope.
//   - 429 and the 5xx family (plus transport failures) are retryable. Every
//     other 4xx is terminal.
//   - On a 401 the token cache is cleared, the token re-minted once, and the
//     request retried once. A second 401 is terminal and is never retried.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Default endpoints. All three are overridable because the token host, the
// management host, and the telemetry host are genuinely three different
// origins and have each moved independently in the past.
const (
	DefaultBaseURL      = "https://web-api.starlink.com"
	DefaultTokenURL     = "https://www.starlink.com/api/auth/connect/token"
	DefaultTelemetryURL = "https://starlink.com/api/public/v2/telemetry/stream"
)

const (
	// Re-mint this far before the stated expiry so a token never dies
	// mid-flight on a slow apply.
	tokenRefreshBuffer = 60 * time.Second
	// Used when the token response omits expires_in.
	fallbackTokenTTL = 900 * time.Second

	defaultMaxAttempts  = 4
	defaultRetryBackoff = 500 * time.Millisecond
)

// Config constructs a Client. Only ClientID and ClientSecret are required.
type Config struct {
	ClientID     string
	ClientSecret string
	BaseURL      string
	TokenURL     string
	TelemetryURL string

	// HTTPClient, Now, and Sleep exist so tests run against httptest with no
	// real clock. Zero values pick sane production defaults.
	HTTPClient *http.Client
	Now        func() time.Time
	Sleep      func(context.Context, time.Duration)

	MaxAttempts  int
	RetryBackoff time.Duration
	UserAgent    string
}

// Client talks to the Starlink Enterprise v2 API. It is safe for concurrent
// use; the token cache is mutex-guarded.
type Client struct {
	clientID     string
	clientSecret string
	baseURL      string
	tokenURL     string
	telemetryURL string
	userAgent    string

	httpClient *http.Client
	now        func() time.Time
	sleep      func(context.Context, time.Duration)

	maxAttempts  int
	retryBackoff time.Duration

	mu          sync.Mutex
	token       string
	tokenExpiry time.Time
}

// New builds a Client from cfg, filling defaults.
func New(cfg Config) (*Client, error) {
	if cfg.ClientID == "" {
		return nil, fmt.Errorf("starlink: client_id is required")
	}
	if cfg.ClientSecret == "" {
		return nil, fmt.Errorf("starlink: client_secret is required")
	}

	c := &Client{
		clientID:     cfg.ClientID,
		clientSecret: cfg.ClientSecret,
		baseURL:      strings.TrimRight(orDefault(cfg.BaseURL, DefaultBaseURL), "/"),
		tokenURL:     orDefault(cfg.TokenURL, DefaultTokenURL),
		telemetryURL: orDefault(cfg.TelemetryURL, DefaultTelemetryURL),
		userAgent:    orDefault(cfg.UserAgent, "terraform-provider-starlink"),
		httpClient:   cfg.HTTPClient,
		now:          cfg.Now,
		sleep:        cfg.Sleep,
		maxAttempts:  cfg.MaxAttempts,
		retryBackoff: cfg.RetryBackoff,
	}
	if c.httpClient == nil {
		c.httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.sleep == nil {
		c.sleep = func(ctx context.Context, d time.Duration) {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
			case <-t.C:
			}
		}
	}
	if c.maxAttempts <= 0 {
		c.maxAttempts = defaultMaxAttempts
	}
	if c.retryBackoff <= 0 {
		c.retryBackoff = defaultRetryBackoff
	}
	return c, nil
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// ---------------------------------------------------------------------------
// Envelope
// ---------------------------------------------------------------------------

// envelope is the ServiceResponse every non-telemetry endpoint returns.
type envelope struct {
	Errors      []json.RawMessage `json:"errors"`
	Warnings    []json.RawMessage `json:"warnings"`
	Information []json.RawMessage `json:"information"`
	IsValid     *bool             `json:"isValid"`
	Content     json.RawMessage   `json:"content"`
}

// messages renders the `errors` array as human-readable strings. Entries are
// sometimes bare strings and sometimes objects with a `message` field, so both
// are handled and anything else is passed through as raw JSON.
func (e envelope) messages() []string {
	out := make([]string, 0, len(e.Errors))
	for _, raw := range e.Errors {
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			out = append(out, s)
			continue
		}
		var obj struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(raw, &obj); err == nil && obj.Message != "" {
			out = append(out, obj.Message)
			continue
		}
		out = append(out, string(raw))
	}
	return out
}

// ---------------------------------------------------------------------------
// Token
// ---------------------------------------------------------------------------

type tokenResponse struct {
	AccessToken string  `json:"access_token"`
	ExpiresIn   float64 `json:"expires_in"`
}

// mintToken always performs a network round trip and replaces the cache.
func (c *Client) mintToken(ctx context.Context) (string, error) {
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.clientID},
		"client_secret": {c.clientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", terminalErr(0, "starlink: building token request failed")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", transportErr(err, "starlink: token request failed")
	}
	defer resp.Body.Close() //nolint:errcheck // nothing actionable on a close failure after the body is read

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		// Never include the body: a token endpoint's error body is the one
		// place a credential can be echoed back at us.
		return "", errorFromStatus(resp.StatusCode, "starlink: token mint failed")
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return "", terminalErr(resp.StatusCode, "starlink: token response had no access_token")
	}

	ttl := fallbackTokenTTL
	if tr.ExpiresIn > 0 {
		ttl = time.Duration(tr.ExpiresIn) * time.Second
	}

	c.mu.Lock()
	c.token = tr.AccessToken
	c.tokenExpiry = c.now().Add(ttl)
	c.mu.Unlock()

	return tr.AccessToken, nil
}

// token returns a cached token when it is comfortably fresh, otherwise mints.
func (c *Client) getToken(ctx context.Context, forceMint bool) (string, error) {
	if !forceMint {
		c.mu.Lock()
		cached, expiry := c.token, c.tokenExpiry
		c.mu.Unlock()
		if cached != "" && c.now().Before(expiry.Add(-tokenRefreshBuffer)) {
			return cached, nil
		}
	}
	return c.mintToken(ctx)
}

func (c *Client) clearToken() {
	c.mu.Lock()
	c.token, c.tokenExpiry = "", time.Time{}
	c.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Request plumbing
// ---------------------------------------------------------------------------

type request struct {
	method string
	// path is appended to the management base URL. Ignored when absoluteURL
	// is set (telemetry lives on another host entirely).
	path        string
	absoluteURL string
	body        any
	// rawBody and contentType carry a pre-encoded payload (multipart upload).
	rawBody     []byte
	contentType string
}

func (c *Client) url(r request) string {
	if r.absoluteURL != "" {
		return r.absoluteURL
	}
	return c.baseURL + r.path
}

func (c *Client) newHTTPRequest(ctx context.Context, r request, token string) (*http.Request, error) {
	var body io.Reader
	contentType := r.contentType

	switch {
	case r.rawBody != nil:
		body = bytes.NewReader(r.rawBody)
	case r.body != nil:
		encoded, err := json.Marshal(r.body)
		if err != nil {
			return nil, terminalErr(0, "starlink: encoding request body failed: %v", err)
		}
		body = bytes.NewReader(encoded)
		if contentType == "" {
			contentType = "application/json"
		}
	}

	req, err := http.NewRequestWithContext(ctx, r.method, c.url(r), body)
	if err != nil {
		return nil, terminalErr(0, "starlink: building request failed: %v", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", c.userAgent)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

// doOnce performs one authenticated round trip, transparently handling the
// single permitted 401 retry: clear the cache, re-mint, retry once. A second
// 401 is terminal so a revoked credential fails fast instead of spinning.
func (c *Client) doOnce(ctx context.Context, r request) (int, []byte, error) {
	token, err := c.getToken(ctx, false)
	if err != nil {
		return 0, nil, err
	}

	status, body, err := c.send(ctx, r, token)
	if err != nil {
		return 0, nil, err
	}
	if status != http.StatusUnauthorized {
		return status, body, nil
	}

	c.clearToken()
	token, err = c.getToken(ctx, true)
	if err != nil {
		return 0, nil, err
	}
	status, body, err = c.send(ctx, r, token)
	if err != nil {
		return 0, nil, err
	}
	if status == http.StatusUnauthorized {
		return status, body, terminalErr(http.StatusUnauthorized,
			"starlink: %s %s unauthorized after token re-mint", r.method, c.url(r))
	}
	return status, body, nil
}

func (c *Client) send(ctx context.Context, r request, token string) (int, []byte, error) {
	req, err := c.newHTTPRequest(ctx, r, token)
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, transportErr(err, "starlink: %s %s network error", r.method, c.url(r))
	}
	defer resp.Body.Close() //nolint:errcheck // nothing actionable on a close failure after the body is read

	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return 0, nil, transportErr(readErr, "starlink: %s %s response read error", r.method, c.url(r))
	}
	return resp.StatusCode, body, nil
}

// doEnvelope runs a request through the retry loop and unwraps the
// ServiceResponse envelope. The returned bytes are the raw `content`.
func (c *Client) doEnvelope(ctx context.Context, r request) (json.RawMessage, error) {
	var lastErr error
	for attempt := 1; attempt <= c.maxAttempts; attempt++ {
		content, err := c.attemptEnvelope(ctx, r)
		if err == nil {
			return content, nil
		}
		lastErr = err
		if !IsRetryable(err) || attempt == c.maxAttempts {
			return nil, err
		}
		// Exponential backoff. Doubling from the base keeps a transient 503
		// from turning into a hot loop against a struggling API.
		c.sleep(ctx, c.retryBackoff*time.Duration(1<<(attempt-1)))
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

// attemptEnvelope is one try: send, classify the status, then enforce the
// envelope contract. The envelope check runs even on HTTP 200, which is the
// whole point: this API reports real failures with a 200 status and an
// `errors` array, and treating that as success is how a broken router config
// gets written to the fleet.
func (c *Client) attemptEnvelope(ctx context.Context, r request) (json.RawMessage, error) {
	status, body, err := c.doOnce(ctx, r)
	if err != nil {
		return nil, err
	}

	var env envelope
	parseErr := json.Unmarshal(body, &env)
	msgs := env.messages()

	if status < 200 || status > 299 {
		e := errorFromStatus(status, "starlink: %s %s failed", r.method, c.url(r))
		e.Envelope = msgs
		return nil, e
	}

	if parseErr != nil {
		return nil, terminalErr(status, "starlink: %s %s returned an unparseable body", r.method, c.url(r))
	}

	// isValid:false OR a non-empty errors array is a failure, HTTP 200 or not.
	if (env.IsValid != nil && !*env.IsValid) || len(msgs) > 0 {
		e := terminalErr(status, "starlink: %s %s rejected by service", r.method, c.url(r))
		e.Envelope = msgs
		return nil, e
	}

	return env.Content, nil
}

// getJSON / postJSON / putJSON unwrap `content` into out.
func (c *Client) callJSON(ctx context.Context, r request, out any) error {
	content, err := c.doEnvelope(ctx, r)
	if err != nil {
		return err
	}
	if out == nil || len(content) == 0 || string(content) == "null" {
		return nil
	}
	if err := json.Unmarshal(content, out); err != nil {
		return terminalErr(0, "starlink: %s %s returned unexpected content shape: %v", r.method, c.url(r), err)
	}
	return nil
}

// multipartFile builds a multipart body with a single file part. The Starlink
// local-content endpoint requires the field name to be exactly "File".
func multipartFile(fieldName, filename, contentType string, data []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)

	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, fieldName, filename))
	h.Set("Content-Type", contentType)

	part, err := w.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(data); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), w.FormDataContentType(), nil
}
