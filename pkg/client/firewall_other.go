//go:build !windows

package client

import "errors"

func RequestWindowsFirewallSetup() (string, error) {
	return "", errors.New("windows firewall setup is available on Windows only")
}

func InstallWindowsFirewallRules() error {
	return errors.New("windows firewall setup is available on Windows only")
}
