//go:build windows

package kernelrpc

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/tailscale/go-winio"
)

func isPipeAddress(addr string) bool {
	return strings.HasPrefix(strings.ToLower(addr), `\\.\pipe\`)
}

func listenSocket(addr string, _ int) (net.Listener, func(), error) {
	if !isPipeAddress(addr) {
		ln, err := net.Listen("unix", addr)
		if err != nil {
			return nil, nil, fmt.Errorf("kernelrpc: listen unix %s: %w", addr, err)
		}
		return ln, func() {}, nil
	}
	if ProbeAddress(addr, 250*time.Millisecond) {
		return nil, nil, fmt.Errorf("kernelrpc: another kernel helper is already running on %s", addr)
	}
	ln, err := winio.ListenPipe(addr, &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;AU)",
		InputBufferSize:    64 * 1024,
		OutputBufferSize:   64 * 1024,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("kernelrpc: listen pipe %s: %w", addr, err)
	}
	return ln, func() {}, nil
}

func dialSocket(ctx context.Context, addr string, timeout time.Duration) (net.Conn, error) {
	if isPipeAddress(addr) {
		dctx := ctx
		var cancel context.CancelFunc
		if _, hasDL := ctx.Deadline(); !hasDL && timeout > 0 {
			dctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		return winio.DialPipeContext(dctx, addr)
	}
	dialer := net.Dialer{Timeout: timeout}
	return dialer.DialContext(ctx, "unix", addr)
}

// ProbeAddress checks whether a Named Pipe or Unix socket responds to a brief connection.
func ProbeAddress(addr string, timeout time.Duration) bool {
	if addr == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := dialSocket(ctx, addr, timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
