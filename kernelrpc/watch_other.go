//go:build !windows

package kernelrpc

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// WatchProcessExit polls process pid until it exits or ctx is canceled.
// If pid exits while ctx is still active, onExit is invoked once.
func WatchProcessExit(ctx context.Context, pid int, onExit func()) {
	if pid <= 0 || onExit == nil {
		return
	}
	check := func() bool {
		err := syscall.Kill(pid, 0)
		return errors.Is(err, syscall.ESRCH)
	}
	if check() {
		if ctx.Err() == nil {
			onExit()
		}
		return
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if check() {
				if ctx.Err() == nil {
					onExit()
				}
				return
			}
		}
	}
}
