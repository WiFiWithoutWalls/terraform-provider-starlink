package client

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// columnarBody is a realistic telemetry stream response: positional rows whose
// meaning comes from a separate column-name list, a router row mixed in with
// the user-terminal rows, and the "ut"-prefixed device ids the stream actually
// emits. This is NOT the ServiceResponse envelope.
const columnarBody = `{
  "data": {
    "columnNamesByDeviceType": {
      "u": ["DeviceType","DeviceId","UtcTimestampNs","DownlinkThroughput","UplinkThroughput",
            "PingLatencyMsAvg","ObstructionPercentTime","Uptime","SignalQuality","ActiveAlerts",
            "H3CellId","CountryCode"],
      "r": ["DeviceType","DeviceId","UtcTimestampNs","WifiUptime"]
    },
    "values": [
      ["u","ut00000000-aaaa",1700000000000000000,125000000,18000000,27.5,0.012,864000,0.97,[1,4],"8a2a1072b59ffff","US"],
      ["r","r0100abcd-bbbb",1700000000000000000,864000],
      ["u","ut00000000-cccc",1700000000000000000,null,null,null,null,null,null,[],"",""],
      ["u","ut99999999-zzzz",1700000000000000000,1,1,1,1,1,1,[],"",""]
    ]
  },
  "metadata": {
    "enums": {
      "AlertsByDeviceType": {
        "u": {"1":"ThermalThrottle","4":"Obstructed"}
      }
    }
  }
}`

func TestParseTelemetryColumnar(t *testing.T) {
	t.Parallel()

	fallback := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	// Callers hold the BARE id; the stream emits it prefixed with "ut".
	got, err := ParseTelemetry([]byte(columnarBody), []string{"00000000-aaaa", "00000000-cccc"}, fallback)
	if err != nil {
		t.Fatalf("ParseTelemetry: %v", err)
	}

	// Two requested user terminals: the router row and the unrequested
	// terminal must both be dropped.
	if len(got) != 2 {
		t.Fatalf("got %d samples, want 2 (router rows and unrequested devices filtered out)", len(got))
	}

	first := got[0]
	// The caller's own id form comes back, not the wire's "ut" form, so
	// downstream lookups keyed by the stored id still resolve.
	if first.DeviceID != "00000000-aaaa" {
		t.Errorf("DeviceID = %q, want the caller's bare form %q", first.DeviceID, "00000000-aaaa")
	}
	if first.DownlinkThroughputBps == nil || *first.DownlinkThroughputBps != 125000000 {
		t.Errorf("DownlinkThroughputBps = %v, want 125000000", first.DownlinkThroughputBps)
	}
	if first.UplinkThroughputBps == nil || *first.UplinkThroughputBps != 18000000 {
		t.Errorf("UplinkThroughputBps = %v, want 18000000", first.UplinkThroughputBps)
	}
	if first.PingLatencyMsAvg == nil || *first.PingLatencyMsAvg != 27.5 {
		t.Errorf("PingLatencyMsAvg = %v, want 27.5", first.PingLatencyMsAvg)
	}
	if first.ObstructionPercent == nil || *first.ObstructionPercent != 0.012 {
		t.Errorf("ObstructionPercent = %v, want 0.012", first.ObstructionPercent)
	}
	if first.SignalQuality == nil || *first.SignalQuality != 0.97 {
		t.Errorf("SignalQuality = %v, want 0.97", first.SignalQuality)
	}
	if first.H3CellID == nil || *first.H3CellID != "8a2a1072b59ffff" {
		t.Errorf("H3CellID = %v, want 8a2a1072b59ffff", first.H3CellID)
	}
	if first.CountryCode == nil || *first.CountryCode != "US" {
		t.Errorf("CountryCode = %v, want US", first.CountryCode)
	}

	// Alert codes resolve through the response's own enum metadata.
	wantAlerts := []string{"ThermalThrottle", "Obstructed"}
	if len(first.Alerts) != len(wantAlerts) {
		t.Fatalf("Alerts = %v, want %v", first.Alerts, wantAlerts)
	}
	for i := range wantAlerts {
		if first.Alerts[i] != wantAlerts[i] {
			t.Errorf("Alerts[%d] = %q, want %q", i, first.Alerts[i], wantAlerts[i])
		}
	}

	// Nanosecond timestamps become real times, not the fallback.
	wantTime := time.Unix(0, 1700000000000000000).UTC()
	if !first.SampledAt.Equal(wantTime) {
		t.Errorf("SampledAt = %v, want %v", first.SampledAt, wantTime)
	}

	// Nulls stay nil rather than collapsing to a misleading zero.
	second := got[1]
	if second.DownlinkThroughputBps != nil {
		t.Errorf("null DownlinkThroughput became %v, want nil", *second.DownlinkThroughputBps)
	}
	if second.H3CellID != nil {
		t.Errorf("empty H3CellId became %v, want nil", *second.H3CellID)
	}
	if len(second.Alerts) != 0 {
		t.Errorf("Alerts = %v, want empty", second.Alerts)
	}
}

func TestParseTelemetryAcceptsPrefixedRequest(t *testing.T) {
	t.Parallel()

	// A caller holding the "ut"-prefixed form must work too, and get its own
	// form back.
	got, err := ParseTelemetry([]byte(columnarBody), []string{"ut00000000-aaaa"}, time.Now())
	if err != nil {
		t.Fatalf("ParseTelemetry: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d samples, want 1", len(got))
	}
	if got[0].DeviceID != "ut00000000-aaaa" {
		t.Errorf("DeviceID = %q, want the caller's prefixed form", got[0].DeviceID)
	}
}

func TestParseTelemetryEmptyAndMalformed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
	}{
		{"no data key", `{}`},
		{"no rows", `{"data":{"columnNamesByDeviceType":{"u":["DeviceType"]},"values":[]}}`},
		{"no columns for user terminals", `{"data":{"columnNamesByDeviceType":{"r":["DeviceType"]},"values":[["r","x"]]}}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseTelemetry([]byte(tc.body), []string{"dev-1"}, time.Now())
			if err != nil {
				t.Fatalf("ParseTelemetry: %v", err)
			}
			if len(got) != 0 {
				t.Errorf("got %d samples, want 0", len(got))
			}
		})
	}

	if _, err := ParseTelemetry([]byte(`not json`), []string{"dev-1"}, time.Now()); err == nil {
		t.Error("expected an error for an unparseable body")
	}
}

func TestParseTelemetryUsesFallbackTimeWhenTimestampMissing(t *testing.T) {
	t.Parallel()

	fallback := time.Date(2029, 6, 1, 12, 0, 0, 0, time.UTC)
	body := `{"data":{"columnNamesByDeviceType":{"u":["DeviceType","DeviceId"]},
	          "values":[["u","dev-1"]]}}`
	got, err := ParseTelemetry([]byte(body), []string{"dev-1"}, fallback)
	if err != nil {
		t.Fatalf("ParseTelemetry: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d samples, want 1", len(got))
	}
	if !got[0].SampledAt.Equal(fallback) {
		t.Errorf("SampledAt = %v, want the fallback %v", got[0].SampledAt, fallback)
	}
}

func TestGetTelemetryHitsTelemetryHostNotManagementHost(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotBody map[string]any

	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		decodeJSONBody(t, r, &gotBody)
		writeJSON(t, w, http.StatusOK, columnarBody)
	})

	got, err := c.GetTelemetry(context.Background(), []string{"00000000-aaaa"})
	if err != nil {
		t.Fatalf("GetTelemetry: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d samples, want 1", len(got))
	}
	if gotPath != "/telemetry" {
		t.Errorf("telemetry hit %q, want the configured telemetry URL path", gotPath)
	}

	// Device ids go ON THE WIRE. Without the filter the API streams the whole
	// account back and we pay an account-wide read for a handful of dishes.
	ids, ok := gotBody["deviceIds"].([]any)
	if !ok {
		t.Fatalf("request body had no deviceIds filter: %v", gotBody)
	}
	// Both id forms are sent because which one the server-side filter expects
	// is unverified; an unmatched value matches nothing rather than erroring.
	want := map[string]bool{"00000000-aaaa": false, "ut00000000-aaaa": false}
	for _, id := range ids {
		if s, ok := id.(string); ok {
			want[s] = true
		}
	}
	for id, seen := range want {
		if !seen {
			t.Errorf("deviceIds filter missing %q; got %v", id, ids)
		}
	}
}

func TestGetTelemetryZeroDevicesNeverHitsTheWire(t *testing.T) {
	t.Parallel()

	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("GetTelemetry called the API for an empty device list")
		writeJSON(t, w, http.StatusOK, `{}`)
	})

	got, err := c.GetTelemetry(context.Background(), nil)
	if err != nil {
		t.Fatalf("GetTelemetry: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d samples, want 0", len(got))
	}
	// An empty filter reads as "no filter" server-side, which would stream the
	// entire account: the exact opposite of asking for nothing.
	if ts.apiCalls.Load() != 0 {
		t.Errorf("api called %d times, want 0", ts.apiCalls.Load())
	}
}
