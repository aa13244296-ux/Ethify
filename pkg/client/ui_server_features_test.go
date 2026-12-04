package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSystemInfoElevation(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	handler := server.setupRoutes()

	req := httptest.NewRequest("GET", "/api/system-info", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on system-info, got %d", rec.Code)
	}

	var res map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("failed to decode system-info response: %v", err)
	}

	if _, exists := res["isAdmin"]; !exists {
		t.Fatalf("expected 'isAdmin' field in system-info response")
	}
}
