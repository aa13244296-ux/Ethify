//go:build !windows

package client

import "errors"

func CleanupStaleLocalRouterRoutes() error {
	return errors.New("local-router route cleanup is only supported on Windows")
}
