//go:build (linux || darwin) && !cgo

package main

import (
	"log"
	"os"
)

// openDesktopWindow provides a compile-safe headless fallback for CGO-disabled
// Linux and macOS builds (for example cross-compilation and CI). Native
// desktop builds are produced with cgo enabled and use desktop_window.go.
func openDesktopWindow(dashboardURL string, _ bool, _ string, _ ...<-chan os.Signal) {
	log.Printf("[Desktop] Native shell unavailable in this headless build; dashboard: %s", dashboardURL)
}
