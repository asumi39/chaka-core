package kernelrpc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type fakeKernel struct {
	mu          sync.Mutex
	lastYAML    string
	lastMode    string
	selected    map[string]string
	closed      int
	flushed     int
	validateErr error
	delayVal    int
	delayErr    error
	stopCount   int
	startCount  int
	reloadCount int
}

func newFakeKernel() *fakeKernel {
	return &fakeKernel{selected: map[string]string{}, delayVal: 42}
}

func (f *fakeKernel) Mode() string     { return "fake" }
func (f *fakeKernel) Privileged() bool { return true }
func (f *fakeKernel) Validate(cfgYAML []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.validateErr != nil {
		return f.validateErr
	}
	if len(cfgYAML) == 0 {
		return fmt.Errorf("empty yaml")
	}
	return nil
}
func (f *fakeKernel) Start(cfgYAML []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastYAML = string(cfgYAML)
	f.startCount++
	return nil
}
func (f *fakeKernel) Reload(cfgYAML []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastYAML = string(cfgYAML)
	f.reloadCount++
	return nil
}
func (f *fakeKernel) Stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopCount++
	return nil
}
func (f *fakeKernel) SetModeFast(mode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastMode = mode
	return nil
}
func (f *fakeKernel) SelectProxy(group, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selected[group] = name
	return nil
}
func (f *fakeKernel) CloseAllConnections() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = 7
	return f.closed
}
func (f *fakeKernel) FlushDNS() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flushed++
}
func (f *fakeKernel) Delay(name, url string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.delayErr != nil {
		return 0, f.delayErr
	}
	return f.delayVal, nil
}

func waitForSocket(t *testing.T, sock string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for socket %s", sock)
}

func TestKernelRPCRoundTrip(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "kernel.sock")
	fk := newFakeKernel()
	srv := NewServer(fk, "v1.19.36", "0.2.0", dir, -1)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnixWithOwner(ctx, sock, -1)
	}()
	waitForSocket(t, sock)
	defer func() {
		cancel()
		<-done
	}()

	cli := NewClient(sock, "v1.19.36")

	info, err := cli.HelperInfo(context.Background())
	if err != nil {
		t.Fatalf("HelperInfo failed: %v", err)
	}
	if info.ProtocolVersion != ProtocolVersion || info.MihomoVersion != "v1.19.36" || info.CoreVersion != "0.2.0" {
		t.Fatalf("unexpected HelperInfo: %+v", info)
	}
	if info.PID != os.Getpid() || info.BinarySHA256 == "" || info.Running {
		t.Fatalf("unexpected PID/hash/running: %+v", info)
	}

	if err := cli.Validate([]byte("mixed-port: 7893\n")); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}
	if err := cli.Validate(nil); err == nil {
		t.Fatalf("expected error on empty Validate")
	}

	if err := cli.Start([]byte("mode: rule\n")); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	info, err = cli.HelperInfo(context.Background())
	if err != nil || !info.Running {
		t.Fatalf("expected running=true after Start, got info=%+v err=%v", info, err)
	}

	if err := cli.Reload([]byte("mode: global\n")); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if err := cli.SetModeFast("global"); err != nil {
		t.Fatalf("SetModeFast failed: %v", err)
	}
	if err := cli.SelectProxy("PROXY", "US-1"); err != nil {
		t.Fatalf("SelectProxy failed: %v", err)
	}
	if closed := cli.CloseAllConnections(); closed != 7 {
		t.Fatalf("CloseAllConnections = %d, want 7", closed)
	}
	cli.FlushDNS()
	delay, err := cli.Delay("US-1", "https://example.com")
	if err != nil || delay != 42 {
		t.Fatalf("Delay = (%d, %v), want (42, nil)", delay, err)
	}
	if err := cli.Stop(); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	info, err = cli.HelperInfo(context.Background())
	if err != nil || info.Running {
		t.Fatalf("expected running=false after Stop, got info=%+v err=%v", info, err)
	}

	fk.mu.Lock()
	defer fk.mu.Unlock()
	if fk.startCount != 1 || fk.reloadCount != 1 || fk.stopCount != 1 || fk.flushed != 1 || fk.lastMode != "global" || fk.selected["PROXY"] != "US-1" {
		t.Fatalf("unexpected kernel state: %+v", fk)
	}
}

func TestKernelRPCUnavailableSocket(t *testing.T) {
	cli := NewClient(filepath.Join(t.TempDir(), "missing.sock"), "v1.19.36")
	if _, err := cli.HelperInfo(context.Background()); err == nil {
		t.Fatalf("expected error for missing socket")
	}
	if cli.Privileged() {
		t.Fatalf("expected Privileged=false for missing socket")
	}
}

func TestKernelRPCErrorPropagation(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "err.sock")
	fk := newFakeKernel()
	fk.delayErr = fmt.Errorf("timeout")
	srv := NewServer(fk, "v1.19.36", "0.2.0", dir, -1)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnixWithOwner(ctx, sock, -1)
	}()
	waitForSocket(t, sock)
	defer func() {
		cancel()
		<-done
	}()

	cli := NewClient(sock, "v1.19.36")
	if _, err := cli.Delay("US-1", "https://example.com"); err == nil {
		t.Fatalf("expected propagated delay error")
	}
}

func TestOwnerPIDWatchdogStopsKernelOnOwnerExit(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "watch.sock")
	fk := newFakeKernel()
	srv := NewServer(fk, "v1.19.36", "0.1.1", dir, -1)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnixWithOwner(ctx, sock, -1)
	}()
	waitForSocket(t, sock)
	defer func() {
		cancel()
		<-done
	}()

	// Spawn a short-lived process that has already exited before the watchdog fires.
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatalf("spawn exited helper process: %v", err)
	}
	deadPID := cmd.Process.Pid

	cli := NewClient(sock, "v1.19.36")
	var out OKResult
	if err := cli.call(context.Background(), "kernel.start", ConfigParams{YAML: []byte("mode: rule\n"), OwnerPID: deadPID}, &out, 5*time.Second); err != nil {
		t.Fatalf("kernel.start with dead owner failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		fk.mu.Lock()
		stops := fk.stopCount
		fk.mu.Unlock()
		if stops >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	fk.mu.Lock()
	stops := fk.stopCount
	fk.mu.Unlock()
	if stops != 1 {
		t.Fatalf("expected owner-PID watchdog to stop kernel exactly once, got %d", stops)
	}

	// Normal kernel.stop must cancel a live owner watcher cleanly without double-stopping.
	if err := cli.call(context.Background(), "kernel.start", ConfigParams{YAML: []byte("mode: rule\n"), OwnerPID: os.Getpid()}, &out, 5*time.Second); err != nil {
		t.Fatalf("kernel.start with live owner failed: %v", err)
	}
	if err := cli.Stop(); err != nil {
		t.Fatalf("kernel.stop failed: %v", err)
	}
	fk.mu.Lock()
	finalStops := fk.stopCount
	fk.mu.Unlock()
	if finalStops != 2 {
		t.Fatalf("expected stopCount=2 after explicit Stop, got %d", finalStops)
	}
}

type homeTrackingKernel struct {
	*fakeKernel
	homeDir string
}

func (h *homeTrackingKernel) SetHomeDir(dir string) error {
	h.mu.Lock()
	h.homeDir = dir
	h.mu.Unlock()
	return nil
}

func TestIsAllowedPeerUID(t *testing.T) {
	cases := []struct {
		name       string
		goos       string
		socketUID  int
		privileged bool
		peerUID    int
		hasCred    bool
		want       bool
	}{
		{"unprivileged allows all", "darwin", -1, false, 100, false, true},
		{"windows allows without peer cred", "windows", -1, true, -1, false, true},
		{"unix fails closed without peer cred", "darwin", -1, true, -1, false, false},
		{"root always allowed", "darwin", -1, true, 0, true, true},
		{"explicit socketUID match", "darwin", 501, true, 501, true, true},
		{"explicit socketUID mismatch", "darwin", 501, true, 502, true, false},
		{"darwin desktop user allowed", "darwin", -1, true, 501, true, true},
		{"darwin system daemon rejected", "darwin", -1, true, 200, true, false},
		{"darwin nobody 65534 rejected", "darwin", -1, true, 65534, true, false},
		{"darwin nobody -2 rejected", "darwin", -1, true, -2, true, false},
		{"linux desktop user allowed", "linux", -1, true, 1000, true, true},
		{"linux system daemon rejected", "linux", -1, true, 501, true, false},
		{"linux nobody 65534 rejected", "linux", -1, true, 65534, true, false},
		{"other unix rejected", "freebsd", -1, true, 1000, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isAllowedPeerUID(tc.goos, tc.socketUID, tc.privileged, tc.peerUID, tc.hasCred)
			if got != tc.want {
				t.Fatalf("isAllowedPeerUID(%q, %d, %v, %d, %v) = %v, want %v",
					tc.goos, tc.socketUID, tc.privileged, tc.peerUID, tc.hasCred, got, tc.want)
			}
		})
	}
}

func TestKernelRPCDynamicDataDir(t *testing.T) {
	base := t.TempDir()
	userDir := filepath.Join(base, "user-data")
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatalf("mkdir userDir: %v", err)
	}
	linkDir := filepath.Join(base, "link-data")
	if err := os.Symlink(userDir, linkDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	sock := filepath.Join(base, "dyn.sock")
	tk := &homeTrackingKernel{fakeKernel: newFakeKernel()}
	srv := NewServer(tk, "v1.19.36", "0.1.3", base, -1)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.ListenUnixWithOwner(ctx, sock, -1)
	}()
	waitForSocket(t, sock)
	defer func() {
		cancel()
		<-done
	}()

	cli := NewClient(sock, "v1.19.36")
	cli.SetDataDir(userDir)
	if err := cli.Start([]byte("mode: rule\n")); err != nil {
		t.Fatalf("Start with valid dynamic DataDir failed: %v", err)
	}
	tk.mu.Lock()
	gotHome := tk.homeDir
	tk.mu.Unlock()
	if gotHome != userDir {
		t.Fatalf("expected kernel homeDir=%q, got %q", userDir, gotHome)
	}

	// Relative path must be rejected.
	cli.SetDataDir("relative/path")
	if err := cli.Validate([]byte("mode: rule\n")); err == nil {
		t.Fatalf("expected error for relative dataDir")
	}

	// Symlink path must be rejected.
	cli.SetDataDir(linkDir)
	if err := cli.Reload([]byte("mode: rule\n")); err == nil {
		t.Fatalf("expected error for symlink dataDir")
	}

	// Non-existent path must be rejected.
	cli.SetDataDir(filepath.Join(base, "does-not-exist"))
	if err := cli.Start([]byte("mode: rule\n")); err == nil {
		t.Fatalf("expected error for missing dataDir")
	}
}


