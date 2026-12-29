package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
	"github.com/asumi39/chaka-core/tailscale"
)

const testBaseYAML = `
port: 7890
socks-port: 7891
mixed-port: 7893
mode: rule
dns:
  enable: true
  listen: 0.0.0.0:1053
tun:
  enable: false
proxies:
  - name: "🇺🇸DR-Hysteria2"
    type: hysteria2
    server: edge1.example.com
    port: 443
  - name: "🇯🇵DR-Hysteria2"
    type: hysteria2
    server: edge2.example.com
    port: 443
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - "🇺🇸DR-Hysteria2"
      - "🇯🇵DR-Hysteria2"
      - DIRECT
rules:
  - IP-CIDR,100.64.0.0/10,DIRECT,no-resolve
  - MATCH,PROXY
`

type mockSysProxy struct {
	mu              sync.Mutex
	enabled         bool
	touched         []string
	cleanedServices []string
}

func (m *mockSysProxy) Enable(host string, port int, bypass []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = true
	m.touched = []string{"Wi-Fi"}
	return nil
}

func (m *mockSysProxy) Disable() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enabled = false
	m.touched = nil
	return nil
}

func (m *mockSysProxy) DisableServices(services []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cleanedServices = append(m.cleanedServices, services...)
	m.enabled = false
	m.touched = nil
	return nil
}

func (m *mockSysProxy) TouchedServices() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.touched)
}

func (m *mockSysProxy) EnsureApplied(host string, port int, bypass []string) (bool, error) {
	return false, nil
}

func TestCrashRecoveryCleansDirtySysProxyAndRestoresBackupYAML(t *testing.T) {
	dir := t.TempDir()

	// Simulate an unclean crash leaving dirty system proxy services and corrupt base.yaml.
	rt := persistedRuntimeState{
		Mode:             "global",
		TunnelMode:       "system_proxy",
		SelectedNode:     "🇯🇵DR-Hysteria2",
		WasConnected:     true,
		SysProxyServices: []string{"Wi-Fi", "Ethernet"},
	}
	rtBytes, _ := json.Marshal(rt)
	if err := os.WriteFile(filepath.Join(dir, "runtime_state.json"), rtBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(":::corrupt:::"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.yaml.bak"), []byte(testBaseYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	sp := &mockSysProxy{}
	k := NewStubKernel()
	ctrl, err := NewController(Options{DataDir: dir, Kernel: k, SysProxy: sp})
	if err != nil {
		t.Fatalf("NewController failed: %v", err)
	}

	if !slices.Equal(sp.cleanedServices, []string{"Wi-Fi", "Ethernet"}) {
		t.Fatalf("expected crash cleanup for Wi-Fi & Ethernet, got %v", sp.cleanedServices)
	}
	snap := ctrl.Snapshot()
	if snap.Mode != v1.ModeGlobal || snap.SelectedNode != "🇯🇵DR-Hysteria2" {
		t.Fatalf("expected persisted mode/node restored, got mode=%s node=%s", snap.Mode, snap.SelectedNode)
	}
	if len(snap.Groups) == 0 {
		t.Fatalf("expected base.yaml restored from backup")
	}
}

func TestSelectNodeFastModeSwitchAndReloadRollback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(testBaseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	k := NewStubKernel()
	sp := &mockSysProxy{}
	ctrl, err := NewController(Options{DataDir: dir, Kernel: k, SysProxy: sp})
	if err != nil {
		t.Fatal(err)
	}

	// Selecting a node while disconnected succeeds and persists.
	if _, err := ctrl.SelectNode(v1.SelectNodeParams{Node: "🇯🇵DR-Hysteria2"}); err != nil {
		t.Fatalf("SelectNode while disconnected failed: %v", err)
	}

	// Connect reapplies selectedNode to kernel.
	if _, err := ctrl.Connect(); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	if got := k.selected[v1.DefaultProxyGroup]; got != "🇯🇵DR-Hysteria2" {
		t.Fatalf("expected selectedNode reapplied on Connect, got %q", got)
	}
	if got := k.selected[globalProxyGroup]; got != "🇯🇵DR-Hysteria2" {
		t.Fatalf("expected GLOBAL group synced on Connect, got %q", got)
	}

	// Switching Smart <-> Global while connected uses fast in-place mode swap (no full Reload).
	reloadsBefore := k.reloadCount
	closedBefore := k.closedCount
	if _, err := ctrl.SetMode(v1.SetModeParams{Mode: v1.ModeGlobal}); err != nil {
		t.Fatalf("SetMode fast failed: %v", err)
	}
	if k.reloadCount != reloadsBefore || k.lastMode != "global" || k.closedCount <= closedBefore {
		t.Fatalf("expected SetModeFast without Reload, reloadBefore=%d after=%d mode=%s closedBefore=%d after=%d",
			reloadsBefore, k.reloadCount, k.lastMode, closedBefore, k.closedCount)
	}
	if got := k.selected[globalProxyGroup]; got != "🇯🇵DR-Hysteria2" {
		t.Fatalf("expected GLOBAL synced after SetModeFast(global), got %q", got)
	}

	// Selecting node while connected closes active connections.
	closedBefore = k.closedCount
	if _, err := ctrl.SelectNode(v1.SelectNodeParams{Node: "🇺🇸DR-Hysteria2"}); err != nil {
		t.Fatalf("SelectNode while connected failed: %v", err)
	}
	if k.closedCount <= closedBefore {
		t.Fatalf("expected CloseAllConnections on live node switch")
	}
	if got := k.selected[globalProxyGroup]; got != "🇺🇸DR-Hysteria2" {
		t.Fatalf("expected GLOBAL updated on live SelectNode, got %q", got)
	}

	// Tailnet switch rolls back activeID if Reload fails.
	prof, err := ctrl.AddEmbeddedTailnet(v1.AddEmbeddedTailnetParams{Name: "Home", AcceptRoutes: true})
	if err != nil {
		t.Fatal(err)
	}
	k.reloadErr = errors.New("simulated reload failure")
	if _, err := ctrl.SwitchTailnet(prof.ID); err == nil {
		t.Fatalf("expected SwitchTailnet error when Reload fails")
	}
	if ctrl.tsMgr.ActiveID() != "" {
		t.Fatalf("expected active tailnet rolled back to empty, got %q", ctrl.tsMgr.ActiveID())
	}
	k.reloadErr = nil

	// ReconcileNetwork flushes DNS cleanly.
	flushedBefore := k.flushedCount
	if _, err := ctrl.ReconcileNetwork(context.Background()); err != nil {
		t.Fatalf("ReconcileNetwork failed: %v", err)
	}
	if k.flushedCount <= flushedBefore {
		t.Fatalf("expected FlushDNS during ReconcileNetwork")
	}

	// Bounded TestDelaysContext honors canceled context.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	rep := ctrl.TestDelaysContext(cctx, v1.TestDelaysParams{})
	if rep.Delays["🇺🇸DR-Hysteria2"] != -1 || rep.Delays["🇯🇵DR-Hysteria2"] != -1 {
		t.Fatalf("expected canceled probes to return -1, got %v", rep.Delays)
	}
	_ = time.Second
}

type mockEngineLoginDriver struct {
	authURL     string
	tailnetName string
	ips         []string
	completeCh  chan struct{}
}

func (d *mockEngineLoginDriver) RunInteractiveLogin(ctx context.Context, _ tailscale.LoginRequest, cb tailscale.LoginCallbacks) (tailscale.LoginResult, error) {
	if cb.OnAuthURL != nil {
		cb.OnAuthURL(d.authURL)
	}
	select {
	case <-d.completeCh:
		return tailscale.LoginResult{TailnetName: d.tailnetName, IPs: d.ips}, nil
	case <-ctx.Done():
		return tailscale.LoginResult{}, ctx.Err()
	}
}

func TestStartTailnetLoginAutoActivatesAndReloadsKernel(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(testBaseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	k := NewStubKernel()
	sp := &mockSysProxy{}
	ctrl, err := NewController(Options{DataDir: dir, Kernel: k, SysProxy: sp})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Connect(); err != nil {
		t.Fatal(err)
	}

	drv := &mockEngineLoginDriver{
		authURL:     "https://login.tailscale.com/a/engine123",
		tailnetName: "work.ts.net",
		ips:         []string{"100.64.0.99"},
		completeCh:  make(chan struct{}),
	}
	ctrl.SetTailnetLoginDriver(drv)

	reloadsBefore := k.ReloadCount()
	prof, err := ctrl.StartTailnetLogin(context.Background(), v1.StartTailnetLoginParams{AcceptRoutes: true})
	if err != nil {
		t.Fatalf("StartTailnetLogin failed: %v", err)
	}
	if prof.Status != "needs_auth" || prof.AuthURL != drv.authURL {
		t.Fatalf("unexpected pending profile: %+v", prof)
	}

	close(drv.completeCh)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap := ctrl.Snapshot()
		if snap.ActiveTailnetID == prof.ID && k.ReloadCount() > reloadsBefore {
			if snap.Tailnets[0].Name != "work.ts.net" {
				t.Fatalf("expected auto-named work.ts.net, got %q", snap.Tailnets[0].Name)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for auto-activation and reload of %s, snap=%+v reloads=%d", prof.ID, ctrl.Snapshot(), k.ReloadCount())
}

func TestServerPushedMigrationAndFallbackRecovery(t *testing.T) {
	const tok = "tokmigrate12345"
	makeHandler := func(advertiseBase string, fallbacks []string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/sub/" + tok + "/chaka/bootstrap":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"api_version":    "1.0",
					"api_base":       advertiseBase,
					"fallback_bases": fallbacks,
					"user": map[string]any{
						"code":          "alice",
						"expires_at":    "2027-01-01",
						"quota":         map[string]any{"total_bytes": 1024},
						"daily_traffic": []any{},
					},
					"nodes": []map[string]any{
						{"name": "🇺🇸DR-Hysteria2", "region": "us", "region_flag": "🇺🇸", "tier": "direct", "protocol": "hysteria2", "title": "Hysteria2"},
					},
					"config": map[string]any{"etag": `"etag1"`, "update_interval_secs": 3600},
				})
			case "/sub/" + tok + "/chaka/config":
				w.Header().Set("ETag", `"etag1"`)
				_, _ = w.Write([]byte(testBaseYAML))
			default:
				http.NotFound(w, r)
			}
		}
	}

	var srvA, srvB *httptest.Server
	srvB = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		makeHandler(srvB.URL, []string{srvA.URL})(w, r)
	}))
	srvA = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		makeHandler(srvB.URL, []string{srvA.URL})(w, r)
	}))
	defer srvA.Close()

	dir := t.TempDir()
	ctrl, err := NewController(Options{DataDir: dir, Kernel: NewStubKernel(), SysProxy: &mockSysProxy{}})
	if err != nil {
		t.Fatal(err)
	}

	// Bind via srvA -> should probe and silently migrate to srvB, keeping srvA as fallback.
	snap, err := ctrl.BindAccount(context.Background(), fmt.Sprintf("%s/sub/%s", srvA.URL, tok))
	if err != nil {
		t.Fatalf("BindAccount failed: %v", err)
	}
	if snap.Account.BaseURL != srvB.URL {
		t.Fatalf("expected silent migration to srvB=%s, got %q", srvB.URL, snap.Account.BaseURL)
	}

	// Confirm persisted account.json recorded srvB and srvA fallback.
	raw, err := os.ReadFile(filepath.Join(dir, "account.json"))
	if err != nil {
		t.Fatal(err)
	}
	var disk persistedAccount
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatal(err)
	}
	if disk.BaseURL != srvB.URL || !slices.Contains(disk.FallbackBases, srvA.URL) {
		t.Fatalf("expected persisted base=%s fallback containing %s, got %+v", srvB.URL, srvA.URL, disk)
	}

	// Simulate srvB going down -> RefreshAccount must automatically fall back to srvA.
	srvB.Close()
	if _, err := ctrl.RefreshAccount(context.Background()); err != nil {
		t.Fatalf("expected RefreshAccount fallback to srvA to succeed, got %v", err)
	}
}

func TestReconcileNetworkInTUNModeDoesNotDropConnectionsOrReload(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(testBaseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	k := NewStubKernel()
	ctrl, err := NewController(Options{DataDir: dir, Kernel: k, SysProxy: &mockSysProxy{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.SetMode(v1.SetModeParams{TunnelMode: v1.TunnelTUN}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.Connect(); err != nil {
		t.Fatal(err)
	}

	flushedBefore := k.flushedCount
	closedBefore := k.closedCount
	reloadsBefore := k.reloadCount

	if _, err := ctrl.ReconcileNetwork(context.Background()); err != nil {
		t.Fatalf("ReconcileNetwork failed: %v", err)
	}
	if k.flushedCount <= flushedBefore {
		t.Fatalf("expected FlushDNS during ReconcileNetwork")
	}
	if k.closedCount != closedBefore {
		t.Fatalf("expected no CloseAllConnections in TUN mode, before=%d after=%d", closedBefore, k.closedCount)
	}
	if k.reloadCount != reloadsBefore {
		t.Fatalf("expected no Reload in TUN mode, before=%d after=%d", reloadsBefore, k.reloadCount)
	}
}

type orderedEventSysProxy struct {
	mu     *sync.Mutex
	events *[]string
}

func (o *orderedEventSysProxy) Enable(host string, port int, bypass []string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	*o.events = append(*o.events, "sysproxy.enable")
	return nil
}

func (o *orderedEventSysProxy) Disable() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	*o.events = append(*o.events, "sysproxy.disable")
	return nil
}

func (o *orderedEventSysProxy) DisableServices(_ []string) error {
	return o.Disable()
}

func (o *orderedEventSysProxy) TouchedServices() []string { return []string{"wininet"} }

func (o *orderedEventSysProxy) EnsureApplied(host string, port int, bypass []string) (bool, error) {
	return false, nil
}

type orderedEventKernel struct {
	*StubKernel
	mu     *sync.Mutex
	events *[]string
}

func (k *orderedEventKernel) Stop() error {
	k.mu.Lock()
	*k.events = append(*k.events, "kernel.stop")
	k.mu.Unlock()
	return k.StubKernel.Stop()
}

func TestDisconnectDisablesSysProxyBeforeKernelStop(t *testing.T) {
	var mu sync.Mutex
	var events []string

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(testBaseYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	sp := &orderedEventSysProxy{mu: &mu, events: &events}
	k := &orderedEventKernel{StubKernel: NewStubKernel(), mu: &mu, events: &events}
	ctrl, err := NewController(Options{DataDir: dir, Kernel: k, SysProxy: sp})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := ctrl.Connect(); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	mu.Lock()
	events = nil
	mu.Unlock()

	ctrl.Disconnect()
	mu.Lock()
	gotDisconnect := slices.Clone(events)
	events = nil
	mu.Unlock()
	if len(gotDisconnect) < 2 || gotDisconnect[0] != "sysproxy.disable" || gotDisconnect[1] != "kernel.stop" {
		t.Fatalf("Disconnect order = %v, want [sysproxy.disable kernel.stop]", gotDisconnect)
	}

	if _, err := ctrl.Connect(); err != nil {
		t.Fatalf("Connect before UnbindAccount failed: %v", err)
	}
	mu.Lock()
	events = nil
	mu.Unlock()

	ctrl.UnbindAccount()
	mu.Lock()
	gotUnbind := slices.Clone(events)
	mu.Unlock()
	if len(gotUnbind) < 2 || gotUnbind[0] != "sysproxy.disable" || gotUnbind[1] != "kernel.stop" {
		t.Fatalf("UnbindAccount order = %v, want [sysproxy.disable kernel.stop]", gotUnbind)
	}
}

