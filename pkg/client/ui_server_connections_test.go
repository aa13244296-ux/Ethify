package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

type testLocalRouter struct {
	status          localRouterStatus
	err             error
	adapterRateCaps map[int]uint64
}

func (r *testLocalRouter) Enable() error {
	if r.err == nil {
		r.status.Active = true
	}
	return r.err
}
func (r *testLocalRouter) Disable() error {
	if r.err == nil {
		r.status.Active = false
	}
	return r.err
}
func (r *testLocalRouter) SetAdapterRateLimits(limits map[int]uint64) error {
	r.adapterRateCaps = make(map[int]uint64, len(limits))
	for index, limit := range limits {
		r.adapterRateCaps[index] = limit
	}
	return r.err
}
func (r *testLocalRouter) Status() localRouterStatus { return r.status }
func (r *testLocalRouter) Close() error              { return r.Disable() }

func TestGameConnectionsEndpointShape(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	handler := server.setupRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/game-connections", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var res struct {
		ScannedAt string `json:"scannedAt"`
		Supported bool   `json:"supported"`
		Note      string `json:"note"`
		Reason    string `json:"reason"`
		Games     []struct {
			GameID      string              `json:"gameId"`
			Name        string              `json:"name"`
			Connections []ProcessConnection `json:"connections"`
		} `json:"games"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if res.ScannedAt == "" {
		t.Fatalf("expected scannedAt to be set")
	}
	if res.Note == "" {
		t.Fatalf("expected the platform note to explain what is scanned")
	}
	if !res.Supported && res.Reason == "" {
		t.Fatalf("an unsupported platform must carry a reason")
	}
	if len(res.Games) == 0 {
		t.Fatalf("expected the game catalog to be reflected in the response")
	}
	for _, game := range res.Games {
		if game.GameID == "" || game.Name == "" {
			t.Fatalf("game entry missing identifiers: %+v", game)
		}
	}
}

func TestLocalRouterToggleEndpoint(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	router := &testLocalRouter{status: localRouterStatus{Available: true, Elevated: true}}
	server.localRouter = router
	handler := server.setupRoutes()

	req := httptest.NewRequest(http.MethodPost, "/api/local-router", bytes.NewBufferString(`{"enabled":true}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !router.status.Active {
		t.Fatal("expected router to be enabled")
	}

	req = httptest.NewRequest(http.MethodPost, "/api/local-router", bytes.NewBufferString(`{"enabled":false}`))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || router.status.Active {
		t.Fatalf("expected router to be disabled, got status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLocalRouterToggleReturnsActivationFailure(t *testing.T) {
	const reason = "Administrator permission is required to create or open the Wintun adapter"
	server := newTestUIServer(t, nil, nil, "")
	server.localRouter = &testLocalRouter{
		status: localRouterStatus{Available: true, Elevated: false},
		err:    errors.New(reason),
	}
	handler := server.setupRoutes()
	request := httptest.NewRequest(http.MethodPost, "/api/local-router", bytes.NewBufferString(`{"enabled":true}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("activation status = %d, want 500: %s", response.Code, response.Body.String())
	}
	var result struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode activation error: %v", err)
	}
	if result.Error != reason {
		t.Fatalf("activation error = %q, want %q", result.Error, reason)
	}
}

func TestLocalRouterRateLimitEndpointPersistsCapAndRemovesItAtZero(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	server.configStore = NewConfigStore(filepath.Join(t.TempDir(), "user_config.json"))
	router := &testLocalRouter{status: localRouterStatus{Available: true}}
	server.localRouter = router
	handler := server.setupRoutes()

	request := httptest.NewRequest(http.MethodPost, "/api/local-router/rate-limit", strings.NewReader(
		`{"interfaceIndex":6,"limitMbps":12.5}`,
	))
	request.Header.Set(dashboardRequestHeader, "1")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("set rate limit status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := server.configStore.Get().AdapterRateCaps[6]; got != 1_562_500 {
		t.Fatalf("stored bytes per second = %d, want 1562500", got)
	}
	if got := router.adapterRateCaps[6]; got != 1_562_500 {
		t.Fatalf("applied bytes per second = %d, want 1562500", got)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/local-router/rate-limit", strings.NewReader(
		`{"interfaceIndex":6,"limitMbps":0}`,
	))
	request.Header.Set(dashboardRequestHeader, "1")
	recorder = httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("clear rate limit status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if _, exists := server.configStore.Get().AdapterRateCaps[6]; exists {
		t.Fatal("zero limit should remove the cap")
	}
	if _, exists := router.adapterRateCaps[6]; exists {
		t.Fatal("zero limit should remove the active cap")
	}
}

func TestLocalRouterRateLimitEndpointValidatesInput(t *testing.T) {
	server := newTestUIServer(t, nil, nil, "")
	server.localRouter = &testLocalRouter{status: localRouterStatus{Available: true}}
	handler := server.setupRoutes()
	for _, body := range []string{
		`{"interfaceIndex":0,"limitMbps":5}`,
		`{"interfaceIndex":6,"limitMbps":-1}`,
		`{"interfaceIndex":6,"limitMbps":1000001}`,
		`{"interfaceIndex":6,"limitMbps":1e999}`,
	} {
		request := httptest.NewRequest(http.MethodPost, "/api/local-router/rate-limit", strings.NewReader(body))
		request.Header.Set(dashboardRequestHeader, "1")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("body %s status = %d, want %d", body, recorder.Code, http.StatusBadRequest)
		}
	}
}
