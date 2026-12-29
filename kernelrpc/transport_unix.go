//go:build !windows

package kernelrpc

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

func listenSocket(addr string, socketUID int) (net.Listener, func(), error) {
	if err := os.MkdirAll(filepath.Dir(addr), 0o755); err != nil {
		return nil, nil, fmt.Errorf("kernelrpc: mkdir socket dir: %w", err)
	}
	if conn, err := net.DialTimeout("unix", addr, 250*time.Millisecond); err == nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("kernelrpc: another kernel helper is already running on %s", addr)
	}
	_ = os.Remove(addr)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("kernelrpc: listen unix %s: %w", addr, err)
	}
	if socketUID >= 0 && IsPrivileged() {
		if err := os.Chown(addr, socketUID, -1); err != nil {
			_ = ln.Close()
			_ = os.Remove(addr)
			return nil, nil, fmt.Errorf("kernelrpc: chown socket %s to uid %d: %w", addr, socketUID, err)
		}
		_ = os.Chmod(addr, 0o600)
	} else if IsPrivileged() {
		// Static SMAppService.daemon mode has no baked-in --socket-uid; Accept() enforces peer UID filtering.
		_ = os.Chmod(addr, 0o666)
	} else {
		_ = os.Chmod(addr, 0o600)
	}
	cleanup := func() {
		_ = os.Remove(addr)
	}
	return ln, cleanup, nil
}

func dialSocket(ctx context.Context, addr string, timeout time.Duration) (net.Conn, error) {
	dialer := net.Dialer{Timeout: timeout}
	return dialer.DialContext(ctx, "unix", addr)
}

// ProbeAddress checks whether an IPC endpoint responds to a brief connection attempt.
func ProbeAddress(addr string, timeout time.Duration) bool {
	if addr == "" {
		return false
	}
	conn, err := net.DialTimeout("unix", addr, timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
