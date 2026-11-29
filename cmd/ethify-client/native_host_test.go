package main

import "testing"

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
