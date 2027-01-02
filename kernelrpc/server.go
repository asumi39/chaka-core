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
	"runtime"
	"sync"
	"time"
)

type homeDirSetter interface {
	SetHomeDir(dir string) error
}

// LogSink captures helper-process log lines and exposes them over kernel.logs.
type LogSink interface {
	Tail(afterSeq uint64, limit int) ([]LogEntry, uint64, string)
	SetLevel(level string) (string, error)
	Append(level, source, msg string)
}

// Server exposes a Kernel exclusively over a local Unix domain socket.
type Server struct {
	kernel        Kernel
	mihomoVersion string
	coreVersion   string
	dataDir       string
	socketUID     int
	logSink       LogSink

	mu            sync.Mutex
	running       bool
	activeDataDir string
	activeUID     int
	watchCancel   context.CancelFunc
	runGen        uint64
}

// NewServer constructs a kernelrpc Server wrapping kernel.
func NewServer(kernel Kernel, mihomoVersion, coreVersion, dataDir string, socketUID int) *Server {
	return &Server{
		kernel:        kernel,
		mihomoVersion: mihomoVersion,
		coreVersion:   coreVersion,
		dataDir:       dataDir,
		socketUID:     socketUID,
		activeDataDir: dataDir,
		activeUID:     socketUID,
	}
}

// SetLogSink installs an optional LogSink exposed via kernel.logs and kernel.setLogLevel.
func (s *Server) SetLogSink(sink LogSink) {
	s.mu.Lock()
	s.logSink = sink
	s.mu.Unlock()
}

func (s *Server) logHelper(level, msg string) {
	s.mu.Lock()
	sink := s.logSink
	s.mu.Unlock()
	if sink != nil {
		sink.Append(level, "helper", msg)
	}
}

func isAllowedPeerUID(goos string, socketUID int, privileged bool, peerUID int, hasPeerCred bool) bool {
	if !privileged {
		return true
	}
	if !hasPeerCred {
		// Named Pipe security descriptor restricts access on Windows; fail closed on Unix.
		return goos == "windows"
	}
	if peerUID == 0 {
		return true
	}
	if socketUID >= 0 {
		return peerUID == socketUID
	}
	switch goos {
	case "darwin":
		return peerUID >= 500 && peerUID != 65534
	case "linux":
		return peerUID >= 1000 && peerUID != 65534
	default:
		return false
	}
}

// Dispatch executes a single kernelrpc request envelope and returns a Response.
func (s *Server) Dispatch(raw []byte) (resp Response) {
	return s.dispatchWithPeer(raw, -1, false)
}

func (s *Server) dispatchWithPeer(raw []byte, peerUID int, hasPeerCred bool) (resp Response) {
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
		if _, _, err := s.applyRequestDataDir(p.DataDir, peerUID, hasPeerCred); err != nil {
			return errResp(req.ID, "invalid_data_dir", err.Error())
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
		effDir, effUID, err := s.applyRequestDataDir(p.DataDir, peerUID, hasPeerCred)
		if err != nil {
			s.logHelper("error", fmt.Sprintf("kernel.start invalid dataDir: %v", err))
			return errResp(req.ID, "invalid_data_dir", err.Error())
		}
		if err := s.kernel.Start(p.YAML); err != nil {
			s.logHelper("error", fmt.Sprintf("kernel.start failed: %v", err))
			return errResp(req.ID, "start_failed", err.Error())
		}
		s.mu.Lock()
		s.running = true
		s.activeDataDir = effDir
		s.activeUID = effUID
		s.armOwnerWatchLocked(p.OwnerPID)
		s.mu.Unlock()
		chownMihomoArtifacts(effDir, effUID)
		s.logHelper("info", fmt.Sprintf("kernel started (ownerPid=%d)", p.OwnerPID))
		return ok(OKResult{OK: true})
	case "kernel.reload":
		var p ConfigParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		effDir, effUID, err := s.applyRequestDataDir(p.DataDir, peerUID, hasPeerCred)
		if err != nil {
			s.logHelper("error", fmt.Sprintf("kernel.reload invalid dataDir: %v", err))
			return errResp(req.ID, "invalid_data_dir", err.Error())
		}
		if err := s.kernel.Reload(p.YAML); err != nil {
			s.logHelper("error", fmt.Sprintf("kernel.reload failed: %v", err))
			return errResp(req.ID, "reload_failed", err.Error())
		}
		s.mu.Lock()
		s.activeDataDir = effDir
		s.activeUID = effUID
		if p.OwnerPID > 0 {
			s.armOwnerWatchLocked(p.OwnerPID)
		}
		s.mu.Unlock()
		chownMihomoArtifacts(effDir, effUID)
		s.logHelper("info", "kernel reloaded")
		return ok(OKResult{OK: true})
	case "kernel.stop":
		s.mu.Lock()
		wasRunning := s.running
		effDir := s.activeDataDir
		effUID := s.activeUID
		s.cancelOwnerWatchLocked()
		s.running = false
		s.mu.Unlock()
		err := s.kernel.Stop()
		chownMihomoArtifacts(effDir, effUID)
		if wasRunning {
			FlushSystemDNSCache()
		}
		if err != nil {
			s.logHelper("error", fmt.Sprintf("kernel.stop failed: %v", err))
			return errResp(req.ID, "stop_failed", err.Error())
		}
		s.logHelper("info", "kernel stopped")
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
	case "kernel.logs":
		var p LogsParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		s.mu.Lock()
		sink := s.logSink
		s.mu.Unlock()
		if sink == nil {
			return ok(LogsResult{Entries: []LogEntry{}, NextSeq: 0, LogLevel: "info"})
		}
		entries, nextSeq, level := sink.Tail(p.AfterSeq, p.Limit)
		if entries == nil {
			entries = []LogEntry{}
		}
		return ok(LogsResult{Entries: entries, NextSeq: nextSeq, LogLevel: level})
	case "kernel.setLogLevel":
		var p LogLevelParams
		if err := decodeParams(req.Params, &p); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		s.mu.Lock()
		sink := s.logSink
		s.mu.Unlock()
		if sink == nil {
			return ok(OKResult{OK: true})
		}
		if _, err := sink.SetLevel(p.Level); err != nil {
			return errResp(req.ID, "bad_params", err.Error())
		}
		return ok(OKResult{OK: true})
	default:
		return errResp(req.ID, "method_not_found", fmt.Sprintf("unknown kernelrpc method %q", req.Method))
	}
}

func (s *Server) applyRequestDataDir(reqDataDir string, peerUID int, hasPeerCred bool) (string, int, error) {
	effUID := -1
	if s.socketUID >= 0 {
		effUID = s.socketUID
	} else if hasPeerCred && peerUID > 0 {
		effUID = peerUID
	}
	if reqDataDir == "" {
		return s.dataDir, effUID, nil
	}
	if !filepath.IsAbs(reqDataDir) {
		return "", -1, fmt.Errorf("dataDir must be an absolute path")
	}
	clean := filepath.Clean(reqDataDir)
	if clean == "/" {
		return "", -1, fmt.Errorf("dataDir cannot be root directory")
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return "", -1, fmt.Errorf("stat dataDir: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", -1, fmt.Errorf("dataDir must be a non-symlink directory")
	}
	if IsPrivileged() && hasPeerCred && peerUID > 0 {
		dirUID, ok := statDirUID(clean)
		if !ok || dirUID != peerUID {
			return "", -1, fmt.Errorf("dataDir owner does not match caller uid %d", peerUID)
		}
	}
	if setter, ok := s.kernel.(homeDirSetter); ok {
		if err := setter.SetHomeDir(clean); err != nil {
			return "", -1, fmt.Errorf("set kernel homeDir: %w", err)
		}
	}
	return clean, effUID, nil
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
	effDir := s.activeDataDir
	effUID := s.activeUID
	s.cancelOwnerWatchLocked()
	s.running = false
	s.mu.Unlock()

	log.Printf("kernelrpc: owner process %d exited; stopping orphaned kernel", pid)
	_ = s.kernel.Stop()
	FlushSystemDNSCache()
	chownMihomoArtifacts(effDir, effUID)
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
		effDir := s.activeDataDir
		effUID := s.activeUID
		s.cancelOwnerWatchLocked()
		s.running = false
		s.mu.Unlock()
		if wasRunning {
			_ = s.kernel.Stop()
			FlushSystemDNSCache()
		}
		chownMihomoArtifacts(effDir, effUID)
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
		peerUID, hasCred := connPeerUID(conn)
		if !isAllowedPeerUID(runtime.GOOS, s.socketUID, IsPrivileged(), peerUID, hasCred) {
			_ = conn.Close()
			continue
		}
		go s.handleConn(conn, peerUID, hasCred)
	}
}

func (s *Server) handleConn(conn net.Conn, peerUID int, hasPeerCred bool) {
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
		resp := s.dispatchWithPeer(line, peerUID, hasPeerCred)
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
	if info, err := os.Lstat(tailnetsDir); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
		_ = filepath.WalkDir(tailnetsDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			_ = os.Lchown(p, uid, -1)
			return nil
		})
	}
	for _, name := range []string{"cache.db", "geoip.metadb", "geosite.dat"} {
		p := filepath.Join(dataDir, name)
		if info, err := os.Lstat(p); err == nil && info.Mode()&os.ModeSymlink == 0 {
			_ = os.Lchown(p, uid, -1)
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
