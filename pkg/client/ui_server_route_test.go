package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRouteDetailReportsOnlyLocalHops(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	handler := server.setupRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/route-detail?gameId=valorant&regionId=asia-sg&relayEndpoint=ignored.example:443", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	var res struct {
		MeasuredAt string `json:"measuredAt"`
		RegionName string `json:"regionName"`
		Hops       []struct {
			ID       string `json:"id"`
			Measured bool   `json:"measured"`
			Reason   string `json:"reason"`
		} `json:"hops"`
		Notes []string `json:"notes"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if res.MeasuredAt == "" || res.RegionName == "" || len(res.Notes) == 0 {
		t.Fatalf("route detail is missing local measurement context: %+v", res)
	}

	seen := map[string]bool{}
	for _, hop := range res.Hops {
		seen[hop.ID] = true
		if !hop.Measured && hop.Reason == "" {
			t.Fatalf("unmeasured hop %q must explain why", hop.ID)
		}
		if hop.ID == "relay" || hop.ID == "tunnel" {
			t.Fatalf("route detail exposed removed remote hop %q", hop.ID)
		}
	}
	for _, id := range []string{"pc", "gateway", "game-server"} {
		if !seen[id] {
			t.Fatalf("expected local hop %q in route detail, got %+v", id, res.Hops)
		}
	}
	if strings.Contains(body, "ignored.example") || strings.Contains(body, `"connected"`) {
		t.Fatalf("route detail returned remote connection data: %s", body)
	}
}

func TestRouteDetailRejectsUnknownRegion(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	handler := server.setupRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/route-detail?gameId=valorant&regionId=not-a-region", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for an unknown region, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestRouteDetailRequiresRegionWithGame(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	handler := server.setupRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/route-detail?gameId=valorant", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without a region, got %d: %s", rec.Code, rec.Body.String())
	}
}
