package client

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleFirewallSetupRequiresPost(t *testing.T) {
	server := &UIServer{}
	request := httptest.NewRequest(http.MethodGet, "/api/firewall/setup", nil)
	response := httptest.NewRecorder()

	server.handleFirewallSetup(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
}
