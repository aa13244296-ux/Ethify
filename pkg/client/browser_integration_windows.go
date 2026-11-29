//go:build windows

package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

func browserNativeMessagingSupported() bool {
	return true
}

func registerBrowserNativeHost(extensionID string) error {
	if !validBrowserExtensionID(extensionID) {
		return errors.New("invalid browser extension ID")
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate Ethify executable: %w", err)
	}
	hostExecutable := browserNativeHostExecutablePath(executable)
	manifest, err := buildBrowserNativeHostManifest(hostExecutable, extensionID)
	if err != nil {
		return err
	}
	manifestPath, err := browserNativeHostManifestPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0700); err != nil {
		return fmt.Errorf("create per-user Native Messaging folder: %w", err)
	}
	if err := os.WriteFile(manifestPath, manifest, 0600); err != nil {
		return fmt.Errorf("write Native Messaging manifest: %w", err)
	}
	for _, path := range browserNativeMessagingRegistryPaths {
		key, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("register Native Messaging host at HKCU\\%s: %w", path, err)
		}
		if err := key.SetStringValue("", manifestPath); err != nil {
			_ = key.Close()
			return fmt.Errorf("set Native Messaging manifest at HKCU\\%s: %w", path, err)
		}
		if err := key.Close(); err != nil {
			return fmt.Errorf("close Native Messaging registry key HKCU\\%s: %w", path, err)
		}
	}
	return nil
}

func readBrowserNativeHostRegistration() (string, bool) {
	manifestPath, err := browserNativeHostManifestPath()
	if err != nil {
		return "", false
	}
	manifestBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", false
	}
	var manifest browserNativeHostManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil || len(manifest.AllowedOrigins) != 1 {
		return "", false
	}
	extensionID := manifest.AllowedOrigins[0]
	const originPrefix = "chrome-extension://"
	if len(extensionID) != len(originPrefix)+32+1 ||
		extensionID[:len(originPrefix)] != originPrefix ||
		extensionID[len(extensionID)-1] != '/' {
		return "", false
	}
	extensionID = extensionID[len(originPrefix) : len(extensionID)-1]
	if !validBrowserExtensionID(extensionID) {
		return "", false
	}
	for _, path := range browserNativeMessagingRegistryPaths {
		key, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
		if err != nil {
			return "", false
		}
		registeredPath, _, err := key.GetStringValue("")
		_ = key.Close()
		if err != nil || !strings.EqualFold(filepath.Clean(registeredPath), filepath.Clean(manifestPath)) {
			return "", false
		}
	}
	return extensionID, true
}
