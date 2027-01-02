//go:build linux

package kernelrpc

import (
	"context"
	"os/exec"
	"time"
)

// FlushSystemDNSCache clears systemd-resolved DNS caches on Linux after TUN teardown.
// Best-effort and never returns an error when systemd-resolved is absent.
func FlushSystemDNSCache() {
	if path, err := exec.LookPath("resolvectl"); err == nil {
		runBestEffort(2*time.Second, path, "flush-caches")
		return
	}
	if path, err := exec.LookPath("systemd-resolve"); err == nil {
		runBestEffort(2*time.Second, path, "--flush-caches")
	}
}

func runBestEffort(timeout time.Duration, name string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_ = exec.CommandContext(ctx, name, args...).Run()
}
