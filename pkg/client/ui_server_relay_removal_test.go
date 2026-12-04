package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRemovedRemoteTunnelAndSquadRoutesReturnNotFound(t *testing.T) {
	handler := newTestUIServer(t, nil, nil, "").setupRoutes()
	paths := []string{
		"/api/connect",
		"/api/disconnect",
		"/api/relays",
		"/api/probe-relays",
		"/api/best-relay",
		"/api/test-relay",
		"/api/ping-relay",
		"/api/add-relay",
		"/api/peer-routing/toggle",
		"/api/full-tunnel/toggle",
		"/api/failover/toggle",
		"/api/failover/history",
		"/api/fec/toggle",
		"/api/dual-path/toggle",
		"/api/game-telemetry",
		"/api/squad/create",
		"/api/squad/join",
		"/api/squad/room",
		"/api/squad/heartbeat",
		"/api/squad/leave",
	}
	for _, path := range paths {
		request := httptest.NewRequest(http.MethodPost, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusNotFound {
			t.Errorf("%s status = %d, want 404: %s", path, response.Code, response.Body.String())
		}
	}
}

func TestStatusContainsOnlyLocalRouterState(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	server.localRouter = &testLocalRouter{status: localRouterStatus{Active: true, Available: true}}

	response := httptest.NewRecorder()
	server.setupRoutes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status endpoint = %d: %s", response.Code, response.Body.String())
	}

	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	for _, key := range []string{"relayAddr", "fullTunnel", "multipathActive", "activeRelayName", "peerRouting"} {
		if _, exists := result[key]; exists {
			t.Errorf("status contains removed remote field %q", key)
		}
	}
	localRouter, ok := result["localRouter"].(map[string]any)
	if !ok || localRouter["active"] != true {
		t.Fatalf("status did not report active local router: %+v", result["localRouter"])
	}
}
