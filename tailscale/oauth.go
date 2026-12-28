//go:build with_gvisor

package tailscale

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/metacubex/tailscale/ipn"
	"github.com/metacubex/tailscale/tsnet"
)

type tsnetLoginDriver struct{}

func defaultLoginDriver() LoginDriver {
	return &tsnetLoginDriver{}
}

func (d *tsnetLoginDriver) RunInteractiveLogin(ctx context.Context, req LoginRequest, cb LoginCallbacks) (LoginResult, error) {
	srv := &tsnet.Server{
		Dir:        req.StateDir,
		Hostname:   req.Hostname,
		ControlURL: "",
		AuthKey:    "",
		Ephemeral:  false,
		Logf:       func(string, ...any) {},
		UserLogf:   func(string, ...any) {},
	}
	if req.ProxyAddr != "" {
		srv.SystemDialer = makeHTTPConnectDialer(req.ProxyAddr)
	}

	if err := srv.Start(); err != nil {
		return LoginResult{}, fmt.Errorf("tailscale: start login helper: %w", err)
	}
	defer srv.Close()

	lc, err := srv.LocalClient()
	if err != nil {
		return LoginResult{}, fmt.Errorf("tailscale: local client: %w", err)
	}

	watcher, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		return LoginResult{}, fmt.Errorf("tailscale: watch ipn bus: %w", err)
	}
	defer watcher.Close()

	loginStarted := false
	lastURL := ""
	var lastState ipn.State

	for {
		n, err := watcher.Next()
		if err != nil {
			if ctx.Err() != nil {
				return LoginResult{}, ctx.Err()
			}
			return LoginResult{}, fmt.Errorf("tailscale: ipn bus error: %w", err)
		}

		if n.BrowseToURL != nil {
			u := strings.TrimSpace(*n.BrowseToURL)
			if u != "" && u != lastURL {
				lastURL = u
				if cb.OnAuthURL != nil {
					cb.OnAuthURL(u)
				}
			}
		}

		if n.State != nil {
			lastState = *n.State
			switch *n.State {
			case ipn.NeedsLogin:
				if !loginStarted {
					loginStarted = true
					if err := lc.StartLoginInteractive(ctx); err != nil {
						return LoginResult{}, fmt.Errorf("tailscale: start interactive login: %w", err)
					}
				}
			case ipn.NeedsMachineAuth:
				if cb.OnStatus != nil {
					cb.OnStatus("needs_auth")
				}
			case ipn.Running:
				res := LoginResult{}
				if st, err := lc.StatusWithoutPeers(ctx); err == nil && st != nil {
					for _, ip := range st.TailscaleIPs {
						res.IPs = append(res.IPs, ip.String())
					}
					if st.CurrentTailnet != nil && strings.TrimSpace(st.CurrentTailnet.Name) != "" {
						res.TailnetName = strings.TrimSpace(st.CurrentTailnet.Name)
					} else if st.Self != nil && strings.TrimSpace(st.Self.HostName) != "" {
						res.TailnetName = strings.TrimSpace(st.Self.HostName)
					}
				}
				return res, nil
			}
		}

		if n.ErrMessage != nil && strings.TrimSpace(*n.ErrMessage) != "" && lastState == ipn.Stopped {
			return LoginResult{}, fmt.Errorf("tailscale: %s", strings.TrimSpace(*n.ErrMessage))
		}
	}
}

// makeHTTPConnectDialer tunnels TCP control-plane dials through the local HTTP mixed-port
// when Chaka is running in System Proxy mode, falling back to a direct dial if the proxy fails.
func makeHTTPConnectDialer(proxyAddr string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	direct := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(network, "tcp") {
			if conn, err := dialViaHTTPConnect(ctx, direct, proxyAddr, addr); err == nil {
				return conn, nil
			}
		}
		return direct.DialContext(ctx, network, addr)
	}
}

func dialViaHTTPConnect(ctx context.Context, d *net.Dialer, proxyAddr, target string) (net.Conn, error) {
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(10 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)

	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Connection: keep-alive\r\n\r\n", target, target); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT %s: %s", target, resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}
