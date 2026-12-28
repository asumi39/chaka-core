//go:build darwin

package kernelrpc

import (
	"context"
	"os"
	"os/exec"
	"time"
)

// FlushSystemDNSCache clears macOS DNS resolver caches (including stale Fake-IP
// 198.18.x.y entries) after TUN teardown. Best-effort and never returns an error.
func FlushSystemDNSCache() {
	runBestEffort(2*time.Second, "/usr/bin/dscacheutil", "-flushcache")
	if os.Geteuid() == 0 {
		runBestEffort(2*time.Second, "/usr/bin/killall", "-HUP", "mDNSResponder")
	}
}

func runBestEffort(timeout time.Duration, name string, args ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_ = exec.CommandContext(ctx, name, args...).Run()
}
