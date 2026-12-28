//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
)

func defaultPaths(_ bool) (dataDir, sock string) {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "chaka"), filepath.Join(os.TempDir(), "chaka.sock")
}

func runMaybeWindowsService(_ string, _ func(ctx context.Context) error) (bool, error) {
	return false, nil
}
