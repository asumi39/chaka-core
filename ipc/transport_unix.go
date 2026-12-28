//go:build !windows

package ipc

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

func listenControlSocket(addr string, socketUID int) (net.Listener, func(), error) {
	if err := os.MkdirAll(filepath.Dir(addr), 0o755); err != nil {
		return nil, nil, fmt.Errorf("ipc: mkdir socket dir: %w", err)
	}
	if conn, err := net.DialTimeout("unix", addr, 250*time.Millisecond); err == nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("ipc: another chaka-daemon is already running on %s", addr)
	}
	_ = os.Remove(addr)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("ipc: listen unix %s: %w", addr, err)
	}
	if socketUID >= 0 {
		if err := os.Chown(addr, socketUID, -1); err != nil {
			_ = ln.Close()
			_ = os.Remove(addr)
			return nil, nil, fmt.Errorf("ipc: chown socket %s to uid %d: %w", addr, socketUID, err)
		}
	}
	_ = os.Chmod(addr, 0o600)
	return ln, func() { _ = os.Remove(addr) }, nil
}
