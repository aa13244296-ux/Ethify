package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNativeMessagingHostRequested(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "explicit host flag", args: []string{"--native-host"}, want: true},
		{name: "Chromium parent window flag", args: []string{"--parent-window=1234"}, want: true},
		{name: "normal app launch", args: []string{"--no-browser"}, want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := nativeMessagingHostRequested(test.args); got != test.want {
				t.Fatalf("nativeMessagingHostRequested(%v) = %t, want %t", test.args, got, test.want)
			}
		})
	}
}

func TestEthifyServiceReadyRequiresBrowserIntegrationAPI(t *testing.T) {
	client := &http.Client{}
	legacy := httptest.NewServer(http.NotFoundHandler())
	defer legacy.Close()
	if ethifyServiceReady(client, legacy.URL) {
		t.Fatal("legacy Ethify server was treated as browser-integration capable")
	}

	current := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/browser-integration" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer current.Close()
	if !ethifyServiceReady(client, current.URL) {
		t.Fatal("current Ethify server was not recognized")
	}
}
