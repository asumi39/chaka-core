//go:build windows

package ipc

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/tailscale/go-winio"
)

func listenControlSocket(addr string, _ int) (net.Listener, func(), error) {
	if !strings.HasPrefix(strings.ToLower(addr), `\\.\pipe\`) {
		ln, err := net.Listen("unix", addr)
		if err != nil {
			return nil, nil, fmt.Errorf("ipc: listen unix %s: %w", addr, err)
		}
		return ln, func() {}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	conn, err := winio.DialPipeContext(ctx, addr)
	cancel()
	if err == nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("ipc: another chaka-daemon is already running on %s", addr)
	}
	ln, err := winio.ListenPipe(addr, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;OW)(A;;GA;;;BA)(A;;GA;;;SY)",
		InputBufferSize:    64 * 1024,
		OutputBufferSize:   64 * 1024,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("ipc: listen pipe %s: %w", addr, err)
	}
	return ln, func() {}, nil
}
