// Package ipc exposes engine.Controller over newline-delimited JSON-RPC v1.
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/asumi39/chaka-core/engine"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

// Server handles JSON-RPC v1 requests over a Unix domain socket.
type Server struct {
	ctrl             *engine.Controller
	onBeforeShutdown func()
	onShutdown       func()
}

func NewServer(ctrl *engine.Controller) *Server {
	return &Server{ctrl: ctrl}
}

// SetOnBeforeShutdown registers an optional callback invoked before core.shutdown
// starts disconnecting, allowing background loops to stop immediately.
func (s *Server) SetOnBeforeShutdown(fn func()) {
	s.onBeforeShutdown = fn
}

// SetOnShutdown registers an optional callback invoked shortly after core.shutdown.
func (s *Server) SetOnShutdown(fn func()) {
	s.onShutdown = fn
}

// Dispatch processes one JSON-RPC v1 request envelope and returns its response.
func (s *Server) Dispatch(ctx context.Context, raw []byte) (resp v1.Response) {
	var req v1.Request
	defer func() {
		if r := recover(); r != nil {
			resp = errResp(req.ID, "internal_panic", fmt.Sprintf("internal error: %v", r))
		}
	}()

	if err := json.Unmarshal(raw, &req); err != nil {
		return errResp("", "invalid_json", err.Error())
	}
	if req.Version != "" && req.Version != v1.Version {
		return errResp(req.ID, "version_mismatch", fmt.Sprintf("unsupported protocol version %q (want %s)", req.Version, v1.Version))
	}

	ok := func(res any) v1.Response {
		return v1.Response{ID: req.ID, Version: v1.Version, Result: res}
	}

	switch req.Method {
	case "core.version":
		return ok(s.ctrl.Version())
	case "core.shutdown":
		// Stop background loops before disconnecting so Proxy Guard or auto-refresh
		// cannot contend for locks during teardown.
		if s.onBeforeShutdown != nil {
			s.onBeforeShutdown()
		}
		// Disconnect synchronously before replying so TUN, system proxy, and DNS
		// caches are cleaned up before the client exits.
		s.ctrl.Disconnect()
		if s.onShutdown != nil {
			fn := s.onShutdown
			go func() {
				time.Sleep(25 * time.Millisecond)
				fn()
			}()
		}
		return ok(map[string]bool{"ok": true})
	case "state.get":
		return ok(s.ctrl.Snapshot())
	case "account.bind", "account.signIn":
		var p v1.BindAccountParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		snap, err := s.ctrl.BindAccount(ctx, p.Input)
		if err != nil {
			return errResp(req.ID, "bind_failed", err.Error())
		}
		return ok(snap)
	case "account.refresh":
		snap, err := s.ctrl.RefreshAccount(ctx)
		if err != nil {
			return errResp(req.ID, "refresh_failed", err.Error())
		}
		return ok(snap)
	case "account.unbind":
		return ok(s.ctrl.UnbindAccount())
	case "proxy.connect":
		snap, err := s.ctrl.Connect()
		if err != nil {
			return errResp(req.ID, "connect_failed", err.Error())
		}
		return ok(snap)
	case "proxy.disconnect":
		return ok(s.ctrl.Disconnect())
	case "proxy.setMode":
		var p v1.SetModeParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		snap, err := s.ctrl.SetMode(p)
		if err != nil {
			return errResp(req.ID, "mode_failed", err.Error())
		}
		return ok(snap)
	case "proxy.selectNode":
		var p v1.SelectNodeParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		snap, err := s.ctrl.SelectNode(p)
		if err != nil {
			return errResp(req.ID, "select_failed", err.Error())
		}
		return ok(snap)
	case "proxy.testDelays":
		var p v1.TestDelaysParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		dctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		return ok(s.ctrl.TestDelaysContext(dctx, p))
	case "network.reconcile":
		snap, err := s.ctrl.ReconcileNetwork(ctx)
		if err != nil {
			return errResp(req.ID, "reconcile_failed", err.Error())
		}
		return ok(snap)
	case "tailnet.list":
		return ok(s.ctrl.TailnetList())
	case "tailnet.addEmbedded":
		var p v1.AddEmbeddedTailnetParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		prof, err := s.ctrl.AddEmbeddedTailnet(p)
		if err != nil {
			return errResp(req.ID, "tailnet_add_failed", err.Error())
		}
		return ok(prof)
	case "tailnet.startLogin":
		var p v1.StartTailnetLoginParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		prof, err := s.ctrl.StartTailnetLogin(ctx, p)
		if err != nil {
			return errResp(req.ID, "tailnet_login_failed", err.Error())
		}
		return ok(prof)
	case "tailnet.cancelLogin":
		var p v1.TailnetIDParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		snap, err := s.ctrl.CancelTailnetLogin(p.ID)
		if err != nil {
			return errResp(req.ID, "tailnet_cancel_failed", err.Error())
		}
		return ok(snap)
	case "tailnet.remove":
		var p v1.TailnetIDParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		list, err := s.ctrl.RemoveTailnet(p.ID)
		if err != nil {
			return errResp(req.ID, "tailnet_remove_failed", err.Error())
		}
		return ok(list)
	case "tailnet.switch":
		var p v1.TailnetIDParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		snap, err := s.ctrl.SwitchTailnet(p.ID)
		if err != nil {
			return errResp(req.ID, "tailnet_switch_failed", err.Error())
		}
		return ok(snap)
	case "tailnet.disconnect":
		snap, err := s.ctrl.DisconnectTailnet()
		if err != nil {
			return errResp(req.ID, "tailnet_disconnect_failed", err.Error())
		}
		return ok(snap)
	case "tailnet.setOptions":
		var p v1.TailnetOptionsParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		prof, err := s.ctrl.SetTailnetOptions(p)
		if err != nil {
			return errResp(req.ID, "tailnet_options_failed", err.Error())
		}
		return ok(prof)
	case "diag.run":
		return ok(s.ctrl.RunDiag(ctx))
	case "update.check":
		var p v1.CheckUpdateParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		uctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		info, err := s.ctrl.CheckUpdate(uctx, p)
		if err != nil {
			return errResp(req.ID, "update_check_failed", err.Error())
		}
		return ok(info)
	case "update.setConfig":
		var p v1.SetUpdateConfigParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		info, err := s.ctrl.SetUpdateConfig(p)
		if err != nil {
			return errResp(req.ID, "update_config_failed", err.Error())
		}
		return ok(info)
	case "logs.tail":
		var p v1.LogsTailParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		return ok(s.ctrl.LogsTail(p))
	case "logs.clear":
		s.ctrl.LogsClear()
		return ok(map[string]bool{"ok": true})
	case "logs.setLevel":
		var p v1.LogsSetLevelParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		lvl, err := s.ctrl.SetLogLevel(p.Level)
		if err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		return ok(map[string]string{"logLevel": lvl})
	default:
		return errResp(req.ID, "method_not_found", fmt.Sprintf("unknown method %q", req.Method))
	}
}

// ListenUnix serves JSON-RPC v1 connections on socketPath until ctx is canceled.
func (s *Server) ListenUnix(ctx context.Context, socketPath string) error {
	return s.ListenUnixWithOwner(ctx, socketPath, -1)
}

// ListenUnixWithOwner serves JSON-RPC v1 connections (Unix socket or Windows Named Pipe),
// guards against clobbering an already-active daemon endpoint, and optionally chowns on Unix.
func (s *Server) ListenUnixWithOwner(ctx context.Context, socketPath string, socketUID int) error {
	ln, cleanup, err := listenControlSocket(socketPath, socketUID)
	if err != nil {
		return err
	}
	defer func() {
		_ = ln.Close()
		cleanup()
	}()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return nil
			}
			continue
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(conn)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(45 * time.Second))
		if !scanner.Scan() {
			return
		}
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		resp := s.Dispatch(ctx, line)
		_ = conn.SetWriteDeadline(time.Now().Add(45 * time.Second))
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func errResp(id, code, msg string) v1.Response {
	return v1.Response{
		ID:      id,
		Version: v1.Version,
		Error:   &v1.RPCError{Code: code, Message: msg},
	}
}
