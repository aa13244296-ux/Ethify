//go:build !windows

package client

import (
	"os"
	"path/filepath"
	"syscall"
)

func freeDiskBytes(path string) (uint64, error) {
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		var stat syscall.Statfs_t
		if err := syscall.Statfs(current, &stat); err == nil {
			return stat.Bavail * uint64(stat.Bsize), nil
		} else if _, statErr := os.Stat(current); statErr == nil {
			return 0, err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return 0, os.ErrNotExist
		}
	}
}
