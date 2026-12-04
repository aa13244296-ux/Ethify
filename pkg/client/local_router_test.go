package client

import (
	"strings"
	"testing"
)

func TestValidateLocalRouterNetworks(t *testing.T) {
	tests := []struct {
		name     string
		networks []DownloadNetwork
		wantErr  bool
	}{
		{name: "no active adapters", wantErr: true},
		{name: "single active adapter", networks: []DownloadNetwork{{InterfaceIndex: 2, Name: "Ethernet"}}},
		{name: "two active adapters", networks: []DownloadNetwork{{InterfaceIndex: 2, Name: "Ethernet"}, {InterfaceIndex: 7, Name: "Wi-Fi"}}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateLocalRouterNetworks(test.networks)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateLocalRouterNetworks() error = %v, wantErr %t", err, test.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "at least one active IPv4 adapter") {
				t.Fatalf("validation error does not explain the adapter requirement: %v", err)
			}
		})
	}
}
