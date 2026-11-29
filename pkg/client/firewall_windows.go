//go:build windows

package client

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

var ethifyFirewallRules = []struct {
	name      string
	direction string
}{
	{name: "Ethify Firewall - Inbound", direction: "in"},
	{name: "Ethify Firewall - Outbound", direction: "out"},
}

func RequestWindowsFirewallSetup() (string, error) {
	if isProcessElevated() {
		if err := InstallWindowsFirewallRules(); err != nil {
			return "", err
		}
		return "Ethify inbound and outbound firewall rules are installed.", nil
	}
	executable, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate Ethify executable: %w", err)
	}
	if err := runAsAdministrator(executable, "--firewall-setup"); err != nil {
		return "", err
	}
	return "Windows elevation prompt started. Approve it to add Ethify's inbound and outbound firewall rules.", nil
}

func InstallWindowsFirewallRules() error {
	if !isProcessElevated() {
		return fmt.Errorf("administrator permission is required to add Ethify firewall rules")
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate Ethify executable: %w", err)
	}
	systemRoot := os.Getenv("SystemRoot")
	if systemRoot == "" {
		return fmt.Errorf("locate Windows System32: SystemRoot is not set")
	}
	netsh := filepath.Join(systemRoot, "System32", "netsh.exe")
	for _, rule := range ethifyFirewallRules {
		args := []string{
			"advfirewall", "firewall", "add", "rule",
			"name=" + rule.name,
			"dir=" + rule.direction,
			"action=allow",
			"program=" + executable,
			"enable=yes",
			"profile=any",
		}
		output, err := exec.Command(netsh, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("add %s firewall rule: %w: %s", rule.direction, err, output)
		}
	}
	return nil
}
