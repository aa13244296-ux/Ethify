//go:build windows

package client

import "testing"

func TestIsMissingFirewallRule(t *testing.T) {
	tests := []struct {
		name   string
		output string
		want   bool
	}{
		{
			name:   "missing legacy rule",
			output: "No rules match the specified criteria.\r\n",
			want:   true,
		},
		{
			name:   "other netsh output",
			output: "The requested operation requires elevation.\r\n",
			want:   false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isMissingFirewallRule([]byte(test.output)); got != test.want {
				t.Fatalf("isMissingFirewallRule(%q) = %t, want %t", test.output, got, test.want)
			}
		})
	}
}
