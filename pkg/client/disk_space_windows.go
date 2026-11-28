//go:build windows

package client

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func freeDiskBytes(path string) (uint64, error) {
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		name, err := windows.UTF16PtrFromString(current)
		if err != nil {
			return 0, err
		}
		var available uint64
		if err := windows.GetDiskFreeSpaceEx(name, &available, nil, nil); err == nil {
			return available, nil
		} else if _, statErr := os.Stat(current); statErr == nil {
			return 0, err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return 0, os.ErrNotExist
		}
	}
}
