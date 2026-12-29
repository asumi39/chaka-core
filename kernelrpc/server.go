package kernelrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Server exposes a Kernel exclusively over a local Unix domain socket.
type Server struct {
	kernel        Kernel
	mihomoVersion string
	coreVersion   string
	dataDir       string
	socketUID     int

	mu          sync.Mutex
	running     bool
	watchCancel context.CancelFunc
	runGen      uint64
}

// NewServer constructs a kernelrpc Server wrapping kernel.
func NewServer(kernel Kernel, mihomoVersion, coreVersion, dataDir string, socketUID int) *Server {
	return &Server{
		kernel:        kernel,
		mihomoVersion: mihomoVersion,
		coreVersion:   coreVersion,
		dataDir:       dataDir,
		socketUID:     socketUID,
	}
}

// Dispatch executes a single kernelrpc request envelope and returns a Response.
func (s *Server) Dispatch(raw []byte) (resp Response) {
	var req Request
	defer func() {
		if r := recover(); r != nil {
			resp = errResp(req.ID, "internal_panic", fmt.Sprintf("kernel helper panic: %v", r))
		}
	}()

	if err := json.Unmarshal(raw, &req); err != nil {
		return errResp("", "invalid_json", err.Error())
	}
	if req.Version != "" && req.Version != ProtocolVersion {
		return errResp(req.ID, "version_mismatch", fmt.Sprintf("unsupported kernelrpc version %q (want %s)", req.Version, ProtocolVersion))
	}

	ok := func(v any) Response {
		data, err := json.Marshal(v)
		if err != nil {
			return errResp(req.ID, "encode_error", err.Error())
		}
		return Response{
			ID:      req.ID,
			Version: ProtocolVersion,
			Result:  data,
		}
	}

	switch req.Method {
	case "kernel.version":
		s.mu.Lock()
		running := s.running
		s.mu.Unlock()
		return ok(Info{
			ProtocolVersion: ProtocolVersion,
			HelperVersion:   HelperVersion,
			MihomoVersion:   s.mihomoVersion,
			CoreVersion:     s.coreVersion,
			BinarySHA256:    ExecutableSHA256(),
			Privileged:      IsPrivileged(),
			Running:         running,
			PID:             os.Getpid(),
		})
	case "kernel.validate":
		var p ConfigParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		if err := s.kernel.Validate(p.YAML); err != nil {
			return errResp(req.ID, "validate_failed", err.Error())
		}
		return ok(OKResult{OK: true})
	case "kernel.start":
		var p ConfigParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		if err := s.kernel.Start(p.YAML); err != nil {
			return errResp(req.ID, "start_failed", err.Error())
		}
		s.mu.Lock()
		s.running = true
		s.armOwnerWatchLocked(p.OwnerPID)
		s.mu.Unlock()
		chownMihomoArtifacts(s.dataDir, s.socketUID)
		return ok(OKResult{OK: true})
	case "kernel.reload":
		var p ConfigParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		if err := s.kernel.Reload(p.YAML); err != nil {
			return errResp(req.ID, "reload_failed", err.Error())
		}
		s.mu.Lock()
		if p.OwnerPID > 0 {
			s.armOwnerWatchLocked(p.OwnerPID)
		}
		s.mu.Unlock()
		chownMihomoArtifacts(s.dataDir, s.socketUID)
		return ok(OKResult{OK: true})
	case "kernel.stop":
		s.mu.Lock()
		wasRunning := s.running
		s.cancelOwnerWatchLocked()
		s.running = false
		s.mu.Unlock()
		err := s.kernel.Stop()
		chownMihomoArtifacts(s.dataDir, s.socketUID)
		if wasRunning {
			FlushSystemDNSCache()
		}
		if err != nil {
			return errResp(req.ID, "stop_failed", err.Error())
		}
		return ok(OKResult{OK: true})
	case "kernel.setModeFast":
		var p ModeParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		if err := s.kernel.SetModeFast(p.Mode); err != nil {
			return errResp(req.ID, "mode_failed", err.Error())
		}
		return ok(OKResult{OK: true})
	case "kernel.selectProxy":
		var p SelectProxyParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		if err := s.kernel.SelectProxy(p.Group, p.Name); err != nil {
			return errResp(req.ID, "select_failed", err.Error())
		}
		return ok(OKResult{OK: true})
	case "kernel.closeAllConnections":
		return ok(CloseResult{Closed: s.kernel.CloseAllConnections()})
	case "kernel.flushDNS":
		s.kernel.FlushDNS()
		return ok(OKResult{OK: true})
	case "kernel.delay":
		var p DelayParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		d, err := s.kernel.Delay(p.Name, p.URL)
		if err != nil {
			return errResp(req.ID, "delay_failed", err.Error())
		}
		return ok(DelayResult{Delay: d})
	default:
		return errResp(req.ID, "method_not_found", fmt.Sprintf("unknown kernelrpc method %q", req.Method))
	}
}

func (s *Server) cancelOwnerWatchLocked() {
	if s.watchCancel != nil {
		s.watchCancel()
		s.watchCancel = nil
	}
	s.runGen++
}

func (s *Server) armOwnerWatchLocked(ownerPID int) {
	s.cancelOwnerWatchLocked()
	if ownerPID <= 0 {
		return
	}
	gen := s.runGen
	wctx, cancel := context.WithCancel(context.Background())
	s.watchCancel = cancel
	go WatchProcessExit(wctx, ownerPID, func() {
		s.stopForDeadOwner(gen, ownerPID)
	})
}

func (s *Server) stopForDeadOwner(gen uint64, pid int) {
	s.mu.Lock()
	if !s.running || s.runGen != gen {
		s.mu.Unlock()
		return
	}
	s.cancelOwnerWatchLocked()
	s.running = false
	s.mu.Unlock()

	log.Printf("kernelrpc: owner process %d exited; stopping orphaned kernel", pid)
	_ = s.kernel.Stop()
	FlushSystemDNSCache()
	chownMihomoArtifacts(s.dataDir, s.socketUID)
}

// ListenUnixWithOwner serves kernelrpc over socketPath (Unix socket or Windows Named Pipe) until ctx is canceled.
func (s *Server) ListenUnixWithOwner(ctx context.Context, socketPath string, socketUID int) error {
	ln, cleanup, err := listenSocket(socketPath, socketUID)
	if err != nil {
		return err
	}
	defer func() {
		_ = ln.Close()
		cleanup()
		s.mu.Lock()
		wasRunning := s.running
		s.cancelOwnerWatchLocked()
		s.running = false
		s.mu.Unlock()
		if wasRunning {
			_ = s.kernel.Stop()
			FlushSystemDNSCache()
		}
		chownMihomoArtifacts(s.dataDir, s.socketUID)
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
		go s.handleConn(conn)
	}
}

func (s *Server) handleConn(conn net.Conn) {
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
		resp := s.Dispatch(line)
		_ = conn.SetWriteDeadline(time.Now().Add(45 * time.Second))
		if err := enc.Encode(resp); err != nil {
			return
		}
	}
}

// chownMihomoArtifacts restores ownership of files created by root mihomo
// so the user-space control plane can always read/write its data directory.
func chownMihomoArtifacts(dataDir string, uid int) {
	if os.Geteuid() != 0 || uid <= 0 || dataDir == "" {
		return
	}
	tailnetsDir := filepath.Join(dataDir, "tailnets")
	if info, err := os.Stat(tailnetsDir); err == nil && info.IsDir() {
		_ = filepath.WalkDir(tailnetsDir, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			_ = os.Chown(p, uid, -1)
			return nil
		})
	}
	for _, name := range []string{"cache.db", "geoip.metadb", "geosite.dat"} {
		p := filepath.Join(dataDir, name)
		if _, err := os.Stat(p); err == nil {
			_ = os.Chown(p, uid, -1)
		}
	}
}

func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func errResp(id, code, msg string) Response {
	return Response{
		ID:      id,
		Version: ProtocolVersion,
		Error:   &RPCError{Code: code, Message: msg},
	}
}
