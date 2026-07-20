package client

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// The telemetry stream flushes a batch when batchSize rows accumulate OR
// maxLingerMs elapses. Requests filtered to a handful of devices never
// accumulate 512 rows, so the linger IS the response latency. 100ms flushed
// before slower dishes' cached rows were assembled and read as empty
// telemetry; one second is still instant for any caller and gives the backend
// a real beat.
const (
	telemetryBatchSize    = 512
	telemetryMaxLingerMs  = 1000
	userTerminalDeviceTyp = "u"
)

// Telemetry is one sample for one user terminal.
type Telemetry struct {
	DeviceID              string
	DownlinkThroughputBps *float64
	UplinkThroughputBps   *float64
	PingLatencyMsAvg      *float64
	ObstructionPercent    *float64
	UptimeSeconds         *float64
	SignalQuality         *float64
	Alerts                []string
	// H3CellID is the approximate location as an H3 cell, when the terminal
	// reports one.
	H3CellID    *string
	CountryCode *string
	SampledAt   time.Time
}

// telemetryResponse is the columnar stream shape. It is NOT the
// ServiceResponse envelope: no errors/isValid/content wrapper, and the rows
// arrive as positional arrays whose meaning comes from a separate column-name
// list keyed by device type.
type telemetryResponse struct {
	Data struct {
		ColumnNamesByDeviceType map[string][]string `json:"columnNamesByDeviceType"`
		Values                  [][]json.RawMessage `json:"values"`
	} `json:"data"`
	Metadata struct {
		Enums struct {
			AlertsByDeviceType map[string]map[string]string `json:"AlertsByDeviceType"`
		} `json:"enums"`
	} `json:"metadata"`
}

// GetTelemetry fetches the latest samples for deviceIDs.
//
// Asking for zero devices never hits the wire: the API reads an empty or
// absent filter as "no filter" and would stream the entire account back, the
// exact opposite of the caller's intent.
func (c *Client) GetTelemetry(ctx context.Context, deviceIDs []string) ([]Telemetry, error) {
	if len(deviceIDs) == 0 {
		return nil, nil
	}

	// The stream reports DeviceIds WITH a "ut" prefix while callers hold the
	// bare stored form. Which form the server-side filter expects is
	// unverified, so both are sent: an unmatched filter value matches nothing
	// rather than erroring. Client-side filtering below is the real guard.
	seen := map[string]bool{}
	var wireIDs []string
	for _, id := range deviceIDs {
		for _, form := range []string{bareDeviceID(id), "ut" + bareDeviceID(id)} {
			if !seen[form] {
				seen[form] = true
				wireIDs = append(wireIDs, form)
			}
		}
	}

	status, body, err := c.doOnce(ctx, request{
		method:      "POST",
		absoluteURL: c.telemetryURL,
		body: map[string]any{
			"batchSize":   telemetryBatchSize,
			"maxLingerMs": telemetryMaxLingerMs,
			"deviceIds":   wireIDs,
		},
	})
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, errorFromStatus(status, "starlink: telemetry stream failed")
	}

	return ParseTelemetry(body, deviceIDs, c.now())
}

func bareDeviceID(id string) string {
	if len(id) >= 2 && strings.EqualFold(id[:2], "ut") {
		return id[2:]
	}
	return id
}

// ParseTelemetry decodes the columnar telemetry body, keeping only rows for
// the requested devices and returning each under the caller's own id form.
//
// It is exported so the parse can be exercised directly: the columnar shape
// (positional rows plus a separate column-name list) is the part of this API
// most likely to shift underneath us.
func ParseTelemetry(body []byte, deviceIDs []string, fallbackTime time.Time) ([]Telemetry, error) {
	var resp telemetryResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, terminalErr(0, "starlink: telemetry stream returned an unparseable body: %v", err)
	}

	columns := resp.Data.ColumnNamesByDeviceType[userTerminalDeviceTyp]
	if len(columns) == 0 || len(resp.Data.Values) == 0 {
		return nil, nil
	}

	index := map[string]int{}
	for i, name := range columns {
		index[name] = i
	}

	// Requested ids, keyed bare, mapping back to the caller's original form so
	// downstream lookups keyed by the stored id still resolve.
	wanted := map[string]string{}
	for _, id := range deviceIDs {
		wanted[bareDeviceID(id)] = id
	}

	alertNames := resp.Metadata.Enums.AlertsByDeviceType[userTerminalDeviceTyp]

	var out []Telemetry
	for _, row := range resp.Data.Values {
		at := func(name string) json.RawMessage {
			i, ok := index[name]
			if !ok || i >= len(row) {
				return nil
			}
			return row[i]
		}

		// Routers ("r") share the stream with user terminals ("u").
		if rawString(at("DeviceType")) != userTerminalDeviceTyp {
			continue
		}
		rawID := rawString(at("DeviceId"))
		if rawID == "" {
			continue
		}
		requestedID, ok := wanted[bareDeviceID(rawID)]
		if !ok {
			continue
		}

		sample := Telemetry{
			DeviceID:              requestedID,
			DownlinkThroughputBps: rawFloat(at("DownlinkThroughput")),
			UplinkThroughputBps:   rawFloat(at("UplinkThroughput")),
			PingLatencyMsAvg:      rawFloat(at("PingLatencyMsAvg")),
			ObstructionPercent:    rawFloat(at("ObstructionPercentTime")),
			UptimeSeconds:         rawFloat(at("Uptime")),
			SignalQuality:         rawFloat(at("SignalQuality")),
			Alerts:                decodeAlerts(at("ActiveAlerts"), alertNames),
			SampledAt:             fallbackTime.UTC(),
		}
		if h3 := rawString(at("H3CellId")); h3 != "" {
			sample.H3CellID = &h3
		}
		if cc := rawString(at("CountryCode")); cc != "" {
			sample.CountryCode = &cc
		}
		if ns := rawFloat(at("UtcTimestampNs")); ns != nil {
			sample.SampledAt = time.Unix(0, int64(*ns)).UTC()
		}
		out = append(out, sample)
	}
	return out, nil
}

// decodeAlerts turns the numeric alert codes into their enum names when the
// response's metadata supplies a mapping, falling back to the raw code.
func decodeAlerts(raw json.RawMessage, names map[string]string) []string {
	if len(raw) == 0 {
		return nil
	}
	var codes []json.RawMessage
	if err := json.Unmarshal(raw, &codes); err != nil {
		return nil
	}
	out := make([]string, 0, len(codes))
	for _, code := range codes {
		key := rawScalarString(code)
		if key == "" {
			continue
		}
		if name, ok := names[key]; ok {
			out = append(out, name)
			continue
		}
		out = append(out, key)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// rawString decodes a JSON string, returning "" for anything else.
func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

// rawScalarString decodes either a JSON string or a JSON number to a string,
// which is what alert codes need: they arrive as numbers but the enum map is
// keyed by their decimal representation.
func rawScalarString(raw json.RawMessage) string {
	if s := rawString(raw); s != "" {
		return s
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	return ""
}

// rawFloat decodes a JSON number, tolerating a numeric string, and returns nil
// for null or anything unparseable.
func rawFloat(raw json.RawMessage) *float64 {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return &f
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return &parsed
		}
	}
	return nil
}
