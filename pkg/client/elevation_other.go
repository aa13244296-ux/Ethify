//go:build !windows

package client

import "os"
import "errors"

func isProcessElevated() bool {
	return os.Geteuid() == 0
}

func relaunchAsAdministrator(string, string) error {
	return errors.New("administrator relaunch is only available on Windows")
}
