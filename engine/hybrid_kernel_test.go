package engine

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/asumi39/chaka-core/kernelrpc"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

type mockHelperServer struct {
	sock string
	ln   net.Listener

	mu         sync.Mutex
	info       kernelrpc.Info
	startCount int
	stopCount  int
	reloadCnt  int
	running    bool
	dataDirs   []string
}

func startMockHelper(t *testing.T, sock string, initial kernelrpc.Info) *mockHelperServer {
	t.Helper()
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen mock helper: %v", err)
	}
	m := &mockHelperServer{sock: sock, ln: ln, info: initial}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go m.handle(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); _ = os.Remove(sock) })
	return m
}

func (m *mockHelperServer) setInfo(info kernelrpc.Info) {
	m.mu.Lock()
	m.info = info
	m.mu.Unlock()
}

func (m *mockHelperServer) handle(conn net.Conn) {
	defer conn.Close()
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 16*1024), 1024*1024)
	enc := json.NewEncoder(conn)
	for sc.Scan() {
		var req kernelrpc.Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			return
		}
		var result any
		switch req.Method {
		case "kernel.version":
			m.mu.Lock()
			inf := m.info
			inf.Running = m.running
			m.mu.Unlock()
			result = inf
		case "kernel.validate":
			var p kernelrpc.ConfigParams
			_ = json.Unmarshal(req.Params, &p)
			m.mu.Lock()
			m.dataDirs = append(m.dataDirs, "validate:"+p.DataDir)
			m.mu.Unlock()
			result = kernelrpc.OKResult{OK: true}
		case "kernel.start":
			var p kernelrpc.ConfigParams
			_ = json.Unmarshal(req.Params, &p)
			m.mu.Lock()
			m.startCount++
			m.running = true
			m.dataDirs = append(m.dataDirs, "start:"+p.DataDir)
			m.mu.Unlock()
			result = kernelrpc.OKResult{OK: true}
		case "kernel.reload":
			var p kernelrpc.ConfigParams
			_ = json.Unmarshal(req.Params, &p)
			m.mu.Lock()
			m.reloadCnt++
			m.dataDirs = append(m.dataDirs, "reload:"+p.DataDir)
			m.mu.Unlock()
			result = kernelrpc.OKResult{OK: true}
		case "kernel.stop":
			m.mu.Lock()
			m.stopCount++
			m.running = false
			m.mu.Unlock()
			result = kernelrpc.OKResult{OK: true}
		default:
			result = kernelrpc.OKResult{OK: true}
		}
		raw, _ := json.Marshal(result)
		_ = enc.Encode(kernelrpc.Response{ID: req.ID, Version: kernelrpc.ProtocolVersion, Result: raw})
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	base := "/tmp"
	if _, err := os.Stat(base); err != nil {
		base = ""
	}
	dir, err := os.MkdirTemp(base, "ck-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestHybridKernelHelperStatuses(t *testing.T) {
	dir := shortTempDir(t)
	missingSock := filepath.Join(dir, "missing-kernel.sock")
	legacySock := filepath.Join(dir, "legacy.sock")

	hk := NewHybridKernel(NewStubKernel(), missingSock, legacySock, "sha-expected")
	if got := hk.HelperStatus(); got.Status != v1.HelperNotInstalled || got.Installed || got.UpToDate {
		t.Fatalf("expected not_installed, got %+v", got)
	}

	// Legacy monolithic socket detection
	legLn, err := net.Listen("unix", legacySock)
	if err != nil {
		t.Fatalf("listen legacy: %v", err)
	}
	defer legLn.Close()
	hk.cachedAt = time.Time{}
	if got := hk.HelperStatus(); got.Status != v1.HelperLegacy || !got.LegacyDetected || got.UpToDate {
		t.Fatalf("expected legacy, got %+v", got)
	}

	// Live mock helper transitions: ready -> outdated -> incompatible
	helperSock := filepath.Join(dir, "kernel.sock")
	mock := startMockHelper(t, helperSock, kernelrpc.Info{
		ProtocolVersion: kernelrpc.ProtocolVersion,
		HelperVersion:   kernelrpc.HelperVersion,
		MihomoVersion:   MihomoVersion,
		BinarySHA256:    "sha-expected",
		Privileged:      true,
		PID:             1234,
	})
	hk2 := NewHybridKernel(NewStubKernel(), helperSock, legacySock, "sha-expected")
	if got := hk2.HelperStatus(); got.Status != v1.HelperReady || !got.Installed || !got.UpToDate {
		t.Fatalf("expected ready, got %+v", got)
	}
	if !hk2.Privileged() {
		t.Fatalf("expected Privileged=true for ready helper")
	}

	// A different whole-binary hash alone must NOT mark the helper outdated.
	mock.setInfo(kernelrpc.Info{
		ProtocolVersion: kernelrpc.ProtocolVersion,
		HelperVersion:   kernelrpc.HelperVersion,
		MihomoVersion:   MihomoVersion,
		BinarySHA256:    "sha-control-plane-changed",
		Privileged:      true,
	})
	hk2.mu.Lock()
	hk2.invalidateCacheLocked()
	hk2.mu.Unlock()
	if got := hk2.HelperStatus(); got.Status != v1.HelperReady || !got.UpToDate {
		t.Fatalf("expected ready despite differing binary hash, got %+v", got)
	}

	// Older helper revision => outdated.
	mock.setInfo(kernelrpc.Info{
		ProtocolVersion: kernelrpc.ProtocolVersion,
		HelperVersion:   "0.9",
		MihomoVersion:   MihomoVersion,
		BinarySHA256:    "sha-expected",
		Privileged:      true,
	})
	hk2.mu.Lock()
	hk2.invalidateCacheLocked()
	hk2.mu.Unlock()
	if got := hk2.HelperStatus(); got.Status != v1.HelperOutdated || got.UpToDate {
		t.Fatalf("expected outdated for old helper version, got %+v", got)
	}

	// Older mihomo core => outdated.
	mock.setInfo(kernelrpc.Info{
		ProtocolVersion: kernelrpc.ProtocolVersion,
		HelperVersion:   kernelrpc.HelperVersion,
		MihomoVersion:   "v0.0.1",
		BinarySHA256:    "sha-expected",
		Privileged:      true,
	})
	hk2.mu.Lock()
	hk2.invalidateCacheLocked()
	hk2.mu.Unlock()
	if got := hk2.HelperStatus(); got.Status != v1.HelperOutdated || got.UpToDate {
		t.Fatalf("expected outdated for old mihomo, got %+v", got)
	}

	mock.setInfo(kernelrpc.Info{
		ProtocolVersion: "2.0",
		HelperVersion:   "2.0",
		MihomoVersion:   MihomoVersion,
		BinarySHA256:    "sha-future",
		Privileged:      true,
	})
	hk2.mu.Lock()
	hk2.invalidateCacheLocked()
	hk2.mu.Unlock()
	if got := hk2.HelperStatus(); got.Status != v1.HelperIncompatible || got.UpToDate {
		t.Fatalf("expected incompatible, got %+v", got)
	}
	if hk2.Privileged() {
		t.Fatalf("expected Privileged=false for incompatible helper")
	}
}

func TestHybridKernelMutualExclusion(t *testing.T) {
	dir := shortTempDir(t)
	helperSock := filepath.Join(dir, "kernel.sock")
	mock := startMockHelper(t, helperSock, kernelrpc.Info{
		ProtocolVersion: kernelrpc.ProtocolVersion,
		HelperVersion:   kernelrpc.HelperVersion,
		MihomoVersion:   MihomoVersion,
		BinarySHA256:    "sha-ok",
		Privileged:      true,
	})
	local := NewStubKernel()
	hk := NewHybridKernel(local, helperSock, "", "sha-ok")

	// Start in local (System Proxy) mode
	hk.SetTargetTUN(false)
	if err := hk.Start([]byte("mode: rule\n")); err != nil {
		t.Fatalf("local Start failed: %v", err)
	}
	if hk.activeBackend != "local" {
		t.Fatalf("expected activeBackend=local, got %q", hk.activeBackend)
	}

	// Switch to remote (TUN) via Reload -> must stop local first, then start remote
	hk.SetTargetTUN(true)
	if err := hk.Reload([]byte("mode: rule\ntun:\n  enable: true\n")); err != nil {
		t.Fatalf("remote Reload switch failed: %v", err)
	}
	local.mu.Lock()
	localRunning := local.running
	local.mu.Unlock()
	if localRunning {
		t.Fatalf("expected local kernel stopped after switching to remote")
	}
	mock.mu.Lock()
	sc, rm := mock.startCount, mock.running
	mock.mu.Unlock()
	if sc != 1 || !rm || hk.activeBackend != "remote" {
		t.Fatalf("expected remote running with startCount=1, got start=%d running=%v backend=%q", sc, rm, hk.activeBackend)
	}

	// Switch back to local -> must stop remote first, then start local
	hk.SetTargetTUN(false)
	if err := hk.Reload([]byte("mode: rule\n")); err != nil {
		t.Fatalf("local Reload switch failed: %v", err)
	}
	mock.mu.Lock()
	stopCnt, rmAfter := mock.stopCount, mock.running
	mock.mu.Unlock()
	if stopCnt != 1 || rmAfter || hk.activeBackend != "local" {
		t.Fatalf("expected remote stopped after switching to local, got stop=%d running=%v backend=%q", stopCnt, rmAfter, hk.activeBackend)
	}
	if err := hk.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
}

func TestControllerSnapshotIncludesHelperAndVersionHash(t *testing.T) {
	dir := t.TempDir()
	hk := NewHybridKernel(NewStubKernel(), filepath.Join(dir, "none.sock"), "", "abc")
	ctrl, err := NewController(Options{DataDir: dir, Kernel: hk})
	if err != nil {
		t.Fatalf("NewController failed: %v", err)
	}
	ver := ctrl.Version()
	if ver.PID != os.Getpid() || ver.BinarySHA256 == "" {
		t.Fatalf("expected populated PID and BinarySHA256, got %+v", ver)
	}
	snap := ctrl.Snapshot()
	if snap.Helper == nil || snap.Helper.Status != v1.HelperNotInstalled {
		t.Fatalf("expected Helper.Status=not_installed in snapshot, got %+v", snap.Helper)
	}
}

func TestHybridKernelPropagatesDataDir(t *testing.T) {
	dir := shortTempDir(t)
	userData := filepath.Join(dir, "user-data")
	helperSock := filepath.Join(dir, "kernel.sock")
	mock := startMockHelper(t, helperSock, kernelrpc.Info{
		ProtocolVersion: kernelrpc.ProtocolVersion,
		HelperVersion:   kernelrpc.HelperVersion,
		MihomoVersion:   MihomoVersion,
		BinarySHA256:    "sha-ok",
		Privileged:      true,
	})
	hk := NewHybridKernel(NewStubKernel(), helperSock, "", "sha-ok")
	hk.SetDataDir(userData)
	hk.SetTargetTUN(true)

	if err := hk.Validate([]byte("mode: rule\n")); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if err := hk.Start([]byte("mode: rule\n")); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := hk.Reload([]byte("mode: global\n")); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}

	mock.mu.Lock()
	got := append([]string(nil), mock.dataDirs...)
	mock.mu.Unlock()
	want := []string{
		"validate:" + userData,
		"start:" + userData,
		"reload:" + userData,
	}
	if len(got) != len(want) {
		t.Fatalf("dataDirs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("dataDirs[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}
