package client

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAddGameValidatesCIDRs(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	handler := server.setupRoutes()

	invalid := map[string]any{
		"id":           "custom-bad",
		"name":         "Bad Custom Game",
		"processNames": []string{"bad.exe"},
		"regions": []map[string]any{
			{"id": "global", "name": "Global", "cidrs": []string{"not-a-cidr"}},
		},
	}
	b, _ := json.Marshal(invalid)
	req := httptest.NewRequest(http.MethodPost, "/api/add-game", bytes.NewReader(b))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected invalid CIDR rejection, got %d: %s", rec.Code, rec.Body.String())
	}

	valid := map[string]any{
		"id":           "custom-good",
		"name":         "Good Custom Game",
		"processNames": []string{"good.exe"},
		"regions": []map[string]any{
			{"id": "global", "name": "Global", "cidrs": []string{"203.0.113.0/24"}},
		},
	}
	b, _ = json.Marshal(valid)
	req = httptest.NewRequest(http.MethodPost, "/api/add-game", bytes.NewReader(b))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected valid game acceptance, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestDetectedProcessesReportsCatalogGames(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	handler := server.setupRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/detected-processes", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res struct {
		ScannedAt string `json:"scannedAt"`
		Games     []struct {
			GameID    string   `json:"gameId"`
			Processes []string `json:"processes"`
			Running   bool     `json:"running"`
		} `json:"games"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(res.Games) == 0 {
		t.Fatalf("expected game statuses, got none")
	}
	if res.ScannedAt == "" {
		t.Fatalf("expected scannedAt to be set")
	}
	for _, g := range res.Games {
		if g.GameID == "" {
			t.Fatalf("game status missing gameId: %+v", g)
		}
	}
}
