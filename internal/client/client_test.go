package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testServer wires an httptest server that serves both the token endpoint and
// the management API, so no test ever touches the network.
type testServer struct {
	*httptest.Server
	tokenCalls atomic.Int64
	apiCalls   atomic.Int64
}

// newTestClient returns a client pointed at handler, with retry sleeps
// neutered so the retry tests run instantly.
func newTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *testServer) {
	t.Helper()

	ts := &testServer{}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			ts.tokenCalls.Add(1)
			if r.Method != http.MethodPost {
				t.Errorf("token request used %s, want POST", r.Method)
			}
			if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
				t.Errorf("token Content-Type = %q, want form encoding", ct)
			}
			if err := r.ParseForm(); err != nil {
				t.Errorf("parsing token form: %v", err)
			}
			if got := r.Form.Get("grant_type"); got != "client_credentials" {
				t.Errorf("grant_type = %q, want client_credentials", got)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":"token-%d","expires_in":900}`, ts.tokenCalls.Load())
			return
		}
		ts.apiCalls.Add(1)
		handler(w, r)
	}))
	t.Cleanup(ts.Close)

	c, err := New(Config{
		ClientID:     "test-id",
		ClientSecret: "test-secret",
		BaseURL:      ts.URL,
		TokenURL:     ts.URL + "/token",
		TelemetryURL: ts.URL + "/telemetry",
		MaxAttempts:  4,
		RetryBackoff: time.Nanosecond,
		Sleep:        func(context.Context, time.Duration) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, ts
}

// decodeJSONBody reads a request body as JSON into out.
func decodeJSONBody(t *testing.T, r *http.Request, out any) {
	t.Helper()
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		t.Errorf("decoding request body: %v", err)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, status int, body string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write([]byte(body)); err != nil {
		t.Errorf("writing response: %v", err)
	}
}

// ---------------------------------------------------------------------------
// The envelope contract: HTTP 200 is NOT success
// ---------------------------------------------------------------------------

func TestEnvelopeFailsOn200(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		// wantMessage is a fragment expected in the surfaced error, so a
		// practitioner sees the service's own words and not just "failed".
		wantMessage string
	}{
		{
			name:        "errors array populated with string entries",
			body:        `{"errors":["config body was rejected"],"warnings":[],"information":[],"isValid":true,"content":{"configId":"cfg-1"}}`,
			wantMessage: "config body was rejected",
		},
		{
			name:        "errors array populated with object entries",
			body:        `{"errors":[{"message":"router 7 is not on this account"}],"isValid":true,"content":null}`,
			wantMessage: "router 7 is not on this account",
		},
		{
			name:        "isValid false with no errors",
			body:        `{"errors":[],"warnings":[],"information":[],"isValid":false,"content":{"configId":"cfg-1"}}`,
			wantMessage: "rejected by service",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				// The status really is 200. That is the whole point.
				writeJSON(t, w, http.StatusOK, tc.body)
			})

			_, err := c.GetRouterConfig(context.Background(), "cfg-1")
			if err == nil {
				t.Fatal("expected an error from an envelope-rejected 200, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantMessage) {
				t.Errorf("error = %q, want it to contain %q", err.Error(), tc.wantMessage)
			}
			// Envelope rejections are terminal: retrying an invalid body just
			// sends the same invalid body again.
			if IsRetryable(err) {
				t.Error("envelope rejection was classified retryable; it must be terminal")
			}
			if got := ts.apiCalls.Load(); got != 1 {
				t.Errorf("api called %d times, want exactly 1 (no retries)", got)
			}
		})
	}
}

func TestEnvelopeSuccessUnwrapsContent(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK, `{
			"errors":[],"warnings":[],"information":[],"isValid":true,
			"content":{"configId":"cfg-1","nickname":"WoW Portal","routerConfigJson":"{\"networks\":[]}"}
		}`)
	})

	got, err := c.GetRouterConfig(context.Background(), "cfg-1")
	if err != nil {
		t.Fatalf("GetRouterConfig: %v", err)
	}
	if got.ConfigID != "cfg-1" {
		t.Errorf("ConfigID = %q, want cfg-1", got.ConfigID)
	}
	if got.Nickname != "WoW Portal" {
		t.Errorf("Nickname = %q, want %q", got.Nickname, "WoW Portal")
	}
}

// ---------------------------------------------------------------------------
// Retry classification
// ---------------------------------------------------------------------------

func TestRetryClassification(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		status       int
		wantAttempts int64
		wantRetried  bool
	}{
		{"429 throttled is retryable", http.StatusTooManyRequests, 4, true},
		{"500 is retryable", http.StatusInternalServerError, 4, true},
		{"502 is retryable", http.StatusBadGateway, 4, true},
		{"503 is retryable", http.StatusServiceUnavailable, 4, true},
		{"504 is retryable", http.StatusGatewayTimeout, 4, true},
		{"400 is terminal", http.StatusBadRequest, 1, false},
		{"403 is terminal", http.StatusForbidden, 1, false},
		{"404 is terminal", http.StatusNotFound, 1, false},
		{"409 is terminal", http.StatusConflict, 1, false},
		{"422 is terminal", http.StatusUnprocessableEntity, 1, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(t, w, tc.status, `{"errors":["boom"],"isValid":false,"content":null}`)
			})

			_, err := c.GetRouterConfig(context.Background(), "cfg-1")
			if err == nil {
				t.Fatalf("expected an error for HTTP %d", tc.status)
			}
			if got := IsRetryable(err); got != tc.wantRetried {
				t.Errorf("IsRetryable = %v, want %v", got, tc.wantRetried)
			}
			if got := StatusOf(err); got != tc.status {
				t.Errorf("StatusOf = %d, want %d", got, tc.status)
			}
			// A retryable status must exhaust MaxAttempts; a terminal one must
			// stop dead after the first response.
			if got := ts.apiCalls.Load(); got != tc.wantAttempts {
				t.Errorf("api called %d times, want %d", got, tc.wantAttempts)
			}
		})
	}
}

func TestRetryRecoversAfterTransient503(t *testing.T) {
	t.Parallel()

	var calls atomic.Int64
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			writeJSON(t, w, http.StatusServiceUnavailable, `{"errors":["try later"],"isValid":false}`)
			return
		}
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{"configId":"cfg-1"}}`)
	})

	got, err := c.GetRouterConfig(context.Background(), "cfg-1")
	if err != nil {
		t.Fatalf("expected recovery after a transient 503, got %v", err)
	}
	if got.ConfigID != "cfg-1" {
		t.Errorf("ConfigID = %q, want cfg-1", got.ConfigID)
	}
	if calls.Load() != 2 {
		t.Errorf("api called %d times, want 2 (one failure, one success)", calls.Load())
	}
}

func TestTransportErrorIsRetryable(t *testing.T) {
	t.Parallel()

	// A server that hangs up mid-response produces a transport error rather
	// than any HTTP status. Those never reached the service, so they retry.
	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Skip("response writer is not hijackable")
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		_ = conn.Close()
	})

	_, err := c.GetRouterConfig(context.Background(), "cfg-1")
	if err == nil {
		t.Fatal("expected a transport error")
	}
	if !IsRetryable(err) {
		t.Errorf("transport error %v was classified terminal; it must be retryable", err)
	}
}

// ---------------------------------------------------------------------------
// Token lifecycle
// ---------------------------------------------------------------------------

func TestTokenRefreshOn401ThenSucceeds(t *testing.T) {
	t.Parallel()

	var apiCalls atomic.Int64
	// httptest serves each request on its own goroutine, so the observed
	// headers need a lock even though the requests are sequential.
	var mu sync.Mutex
	var sawTokens []string

	c, ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sawTokens = append(sawTokens, r.Header.Get("Authorization"))
		mu.Unlock()
		// First call rejects the (valid, cached) token; the second accepts.
		if apiCalls.Add(1) == 1 {
			writeJSON(t, w, http.StatusUnauthorized, `{"errors":["expired"],"isValid":false}`)
			return
		}
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{"configId":"cfg-1"}}`)
	})

	got, err := c.GetRouterConfig(context.Background(), "cfg-1")
	if err != nil {
		t.Fatalf("expected success after a token re-mint, got %v", err)
	}
	if got.ConfigID != "cfg-1" {
		t.Errorf("ConfigID = %q, want cfg-1", got.ConfigID)
	}
	if ts.tokenCalls.Load() != 2 {
		t.Errorf("token minted %d times, want 2 (initial + re-mint after 401)", ts.tokenCalls.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sawTokens) != 2 {
		t.Fatalf("api saw %d requests, want 2", len(sawTokens))
	}
	// The retry must actually carry the NEW token, not replay the stale one.
	if sawTokens[0] == sawTokens[1] {
		t.Errorf("retry reused the rejected token %q; the cache was not cleared", sawTokens[0])
	}
	if sawTokens[1] != "Bearer token-2" {
		t.Errorf("retry Authorization = %q, want %q", sawTokens[1], "Bearer token-2")
	}
}

func TestSecond401IsTerminal(t *testing.T) {
	t.Parallel()

	// A credential that has actually been revoked returns 401 forever. That
	// must fail fast rather than spinning through the retry budget.
	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusUnauthorized, `{"errors":["unauthorized"],"isValid":false}`)
	})

	_, err := c.GetRouterConfig(context.Background(), "cfg-1")
	if err == nil {
		t.Fatal("expected an error when both attempts return 401")
	}
	if IsRetryable(err) {
		t.Error("a second 401 was classified retryable; a revoked credential must be terminal")
	}
	if StatusOf(err) != http.StatusUnauthorized {
		t.Errorf("StatusOf = %d, want 401", StatusOf(err))
	}
	if !strings.Contains(err.Error(), "unauthorized after token re-mint") {
		t.Errorf("error = %q, want it to name the re-mint failure", err.Error())
	}
	// Exactly two API calls: the original and the one retry. No more.
	if got := ts.apiCalls.Load(); got != 2 {
		t.Errorf("api called %d times, want exactly 2", got)
	}
	if got := ts.tokenCalls.Load(); got != 2 {
		t.Errorf("token minted %d times, want exactly 2", got)
	}
}

func TestTokenIsCachedAcrossCalls(t *testing.T) {
	t.Parallel()

	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{"configId":"cfg-1"}}`)
	})

	for i := 0; i < 3; i++ {
		if _, err := c.GetRouterConfig(context.Background(), "cfg-1"); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if got := ts.tokenCalls.Load(); got != 1 {
		t.Errorf("token minted %d times across 3 calls, want 1 (cached)", got)
	}
}

func TestTokenRefreshesBeforeExpiry(t *testing.T) {
	t.Parallel()

	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{"configId":"cfg-1"}}`)
	})

	// Freeze time, then jump past the refresh buffer. The 900s token is still
	// nominally valid, but within the buffer it must be re-minted rather than
	// risked on a slow request.
	base := time.Now()
	now := base
	c.now = func() time.Time { return now }

	if _, err := c.GetRouterConfig(context.Background(), "cfg-1"); err != nil {
		t.Fatalf("first call: %v", err)
	}
	now = base.Add(900*time.Second - 30*time.Second)
	if _, err := c.GetRouterConfig(context.Background(), "cfg-1"); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if got := ts.tokenCalls.Load(); got != 2 {
		t.Errorf("token minted %d times, want 2 (re-minted inside the refresh buffer)", got)
	}
}

func TestTokenMintFailureIsClassified(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(ts.Close)

	c, err := New(Config{
		ClientID: "id", ClientSecret: "secret",
		BaseURL: ts.URL, TokenURL: ts.URL + "/token",
		MaxAttempts: 2, RetryBackoff: time.Nanosecond,
		Sleep: func(context.Context, time.Duration) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	_, err = c.GetRouterConfig(context.Background(), "cfg-1")
	if err == nil {
		t.Fatal("expected a token mint failure")
	}
	if !IsRetryable(err) {
		t.Error("a 500 from the token endpoint should be retryable")
	}
	// The credential must never appear in an error surfaced to a practitioner.
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("error leaked the client secret: %q", err.Error())
	}
}

func TestNewRequiresCredentials(t *testing.T) {
	t.Parallel()

	if _, err := New(Config{ClientSecret: "s"}); err == nil {
		t.Error("expected an error when client_id is missing")
	}
	if _, err := New(Config{ClientID: "i"}); err == nil {
		t.Error("expected an error when client_secret is missing")
	}
}

func TestDefaultsAreApplied(t *testing.T) {
	t.Parallel()

	c, err := New(Config{ClientID: "i", ClientSecret: "s"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.baseURL != DefaultBaseURL {
		t.Errorf("baseURL = %q, want %q", c.baseURL, DefaultBaseURL)
	}
	if c.tokenURL != DefaultTokenURL {
		t.Errorf("tokenURL = %q, want %q", c.tokenURL, DefaultTokenURL)
	}
	// Telemetry is deliberately a different host from the management API.
	if c.telemetryURL != DefaultTelemetryURL {
		t.Errorf("telemetryURL = %q, want %q", c.telemetryURL, DefaultTelemetryURL)
	}
	if c.baseURL == c.telemetryURL {
		t.Error("telemetry URL must not default to the management base URL")
	}
}

func TestBaseURLTrailingSlashIsTrimmed(t *testing.T) {
	t.Parallel()

	c, err := New(Config{ClientID: "i", ClientSecret: "s", BaseURL: "https://example.test/"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.baseURL != "https://example.test" {
		t.Errorf("baseURL = %q, want the trailing slash trimmed", c.baseURL)
	}
}

// ---------------------------------------------------------------------------
// Envelope message extraction
// ---------------------------------------------------------------------------

func TestEnvelopeMessages(t *testing.T) {
	t.Parallel()

	var env envelope
	body := `{"errors":["plain",{"message":"structured"},{"code":42},null]}`
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := env.messages()
	want := []string{"plain", "structured", `{"code":42}`}
	if len(got) != len(want) {
		t.Fatalf("messages = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("messages[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
