//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
)

func defaultPaths(kernelHelper bool) (dataDir, sock string) {
	if kernelHelper {
		if runtime.GOOS == "darwin" {
			return "/Library/Application Support/Chaka/kernel", "/var/run/chaka-kernel.sock"
		}
		return "/var/lib/chaka", "/var/run/chaka-kernel.sock"
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "chaka"), filepath.Join(os.TempDir(), "chaka.sock")
}

func runMaybeWindowsService(_ string, _ func(ctx context.Context) error) (bool, error) {
	return false, nil
}
