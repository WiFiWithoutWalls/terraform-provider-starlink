package client

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestListUserTerminalsPaginates(t *testing.T) {
	t.Parallel()

	c, ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		switch page {
		case "0":
			writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{
				"results":[
					{"userTerminalId":"ut-1","nickname":"Dish 1","serviceLineNumber":"SL-1",
					 "routers":[{"routerId":"r-1","nickname":"Router 1","configId":"cfg-portal"}]}
				],
				"isLastPage":false}}`)
		case "1":
			writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{
				"results":[
					{"userTerminalId":"ut-2","nickname":null,"serviceLineNumber":null,
					 "routers":[{"routerId":"r-2","nickname":null,"configId":null}]}
				],
				"isLastPage":true}}`)
		default:
			t.Errorf("unexpected page %q; pagination should have stopped", page)
			writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{"results":[],"isLastPage":true}}`)
		}
	})

	got, err := c.ListUserTerminals(context.Background())
	if err != nil {
		t.Fatalf("ListUserTerminals: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d terminals, want 2", len(got))
	}
	if ts.apiCalls.Load() != 2 {
		t.Errorf("api called %d times, want 2", ts.apiCalls.Load())
	}

	if got[0].DeviceID != "ut-1" {
		t.Errorf("DeviceID = %q, want ut-1", got[0].DeviceID)
	}
	if got[0].Routers[0].ConfigID == nil || *got[0].Routers[0].ConfigID != "cfg-portal" {
		t.Errorf("assigned config did not decode: %+v", got[0].Routers[0])
	}
	// An unassigned router must read as nil, not as an empty string that
	// would look like a real config id downstream.
	if got[1].Routers[0].ConfigID != nil {
		t.Errorf("unassigned router ConfigID = %v, want nil", *got[1].Routers[0].ConfigID)
	}
	if got[1].Nickname != nil {
		t.Errorf("null nickname = %v, want nil", *got[1].Nickname)
	}
}

// A response missing isLastPage must still terminate: a short page means the
// end. Without this, a malformed response loops until the page cap.
func TestListUserTerminalsStopsOnShortPageWithoutFlag(t *testing.T) {
	t.Parallel()

	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK,
			`{"errors":[],"isValid":true,"content":{"results":[{"userTerminalId":"ut-1"}]}}`)
	})

	got, err := c.ListUserTerminals(context.Background())
	if err != nil {
		t.Fatalf("ListUserTerminals: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d terminals, want 1", len(got))
	}
	if ts.apiCalls.Load() != 1 {
		t.Errorf("api called %d times, want 1", ts.apiCalls.Load())
	}
}

// A full page that never sets isLastPage must not spin forever.
func TestListUserTerminalsHasARunawayBackstop(t *testing.T) {
	t.Parallel()

	var page strings.Builder
	page.WriteString(`{"errors":[],"isValid":true,"content":{"results":[`)
	for i := 0; i < fleetPageSize; i++ {
		if i > 0 {
			page.WriteByte(',')
		}
		fmt.Fprintf(&page, `{"userTerminalId":"ut-%d"}`, i)
	}
	page.WriteString(`]}}`)
	body := page.String()

	c, ts := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK, body)
	})

	got, err := c.ListUserTerminals(context.Background())
	if err != nil {
		t.Fatalf("ListUserTerminals: %v", err)
	}
	if ts.apiCalls.Load() != maxFleetPages {
		t.Errorf("api called %d times, want the %d page cap", ts.apiCalls.Load(), maxFleetPages)
	}
	if len(got) != fleetPageSize*maxFleetPages {
		t.Errorf("got %d terminals, want %d", len(got), fleetPageSize*maxFleetPages)
	}
}

func TestListServiceLines(t *testing.T) {
	t.Parallel()

	c, _ := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, http.StatusOK, `{"errors":[],"isValid":true,"content":{
			"results":[
				{"serviceLineNumber":"SL-1","nickname":"Rental 1","productReferenceId":"prod-a",
				 "optInProductId":"prod-opt","active":true,"startDate":"2026-01-01","endDate":null}
			],
			"isLastPage":true,"totalCount":1}}`)
	})

	got, err := c.ListServiceLines(context.Background())
	if err != nil {
		t.Fatalf("ListServiceLines: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d service lines, want 1", len(got))
	}
	line := got[0]
	if line.ServiceLineNumber != "SL-1" || !line.Active || line.ProductReferenceID != "prod-a" {
		t.Errorf("service line decoded wrong: %+v", line)
	}
	if line.EndDate != nil {
		t.Errorf("null endDate = %v, want nil", *line.EndDate)
	}
	if line.OptInProductID == nil || *line.OptInProductID != "prod-opt" {
		t.Errorf("optInProductId did not decode: %+v", line.OptInProductID)
	}
}
