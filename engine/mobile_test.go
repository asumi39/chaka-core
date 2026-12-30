package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

func TestMobileModeRequiresTunFDAndKeepsTUNInvariantOnTailnetSwitch(t *testing.T) {
	dir := t.TempDir()
	baseYAML := `
mixed-port: 7893
mode: rule
dns:
  enable: true
  nameserver-policy:
    "+.ts.net":
      - "100.100.100.100"
tun:
  enable: false
proxies:
  - name: "🇺🇸DR-Hysteria2"
    type: hysteria2
    server: edge1.example.com
    port: 443
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - "🇺🇸DR-Hysteria2"
      - DIRECT
rules:
  - IP-CIDR,100.64.0.0/10,DIRECT,no-resolve
  - MATCH,PROXY
`
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := NewStubKernel()
	c, err := NewController(Options{
		DataDir:    dir,
		Kernel:     stub,
		MobileMode: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if snap := c.Snapshot(); snap.TunnelMode != v1.TunnelTUN {
		t.Fatalf("expected TunnelTUN default in mobile mode, got %s", snap.TunnelMode)
	}

	// Connecting without a valid TUN FD must fail cleanly.
	if _, err := c.Connect(); err == nil {
		t.Fatalf("expected Connect() without TUN FD to fail in mobile mode")
	}

	c.SetTunFD(77)
	if _, err := c.Connect(); err != nil {
		t.Fatalf("Connect() with TUN FD failed: %v", err)
	}
	first := string(stub.LastYAML())
	if !strings.Contains(first, "file-descriptor: 77") {
		t.Fatalf("expected file-descriptor: 77 in compiled YAML:\n%s", first)
	}
	if got := c.localProxyURL(); got != "http://127.0.0.1:7893" {
		t.Fatalf("expected mobile connected localProxyURL to route via mixed-port, got %q", got)
	}

	// Adding and activating an embedded tailnet must reload while keeping file-descriptor intact.
	prof, err := c.AddEmbeddedTailnet(v1.AddEmbeddedTailnetParams{
		Name:         "Home",
		AuthKey:      "tskey-auth-test",
		AcceptRoutes: true,
	})
	if err != nil {
		t.Fatalf("AddEmbeddedTailnet failed: %v", err)
	}
	if _, err := c.SwitchTailnet(prof.ID); err != nil {
		t.Fatalf("SwitchTailnet failed: %v", err)
	}
	reloaded := string(stub.LastYAML())
	if !strings.Contains(reloaded, "file-descriptor: 77") {
		t.Fatalf("expected file-descriptor: 77 preserved after tailnet reload:\n%s", reloaded)
	}
	if !strings.Contains(reloaded, "DOMAIN-SUFFIX,ts.net,chaka-ts-"+prof.ID) {
		t.Fatalf("expected tailnet rule injected after switch:\n%s", reloaded)
	}
	if strings.Contains(reloaded, "route-exclude-address") {
		t.Fatalf("expected route-exclude-address stripped in mobile FD mode:\n%s", reloaded)
	}

	c.Disconnect()
	if got := c.localProxyURL(); got != "" {
		t.Fatalf("expected empty localProxyURL after Disconnect, got %q", got)
	}
	if _, err := c.Connect(); err == nil {
		t.Fatalf("expected Disconnect() to clear tunFD so re-Connect requires fresh FD")
	}
}

func TestPrefetchRuleProvidersDownloadsReferencedOnly(t *testing.T) {
	var usedHits, unusedHits, cachedHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/used.txt":
			usedHits.Add(1)
			_, _ = w.Write([]byte("payload:\n  - '+.example.com'\n"))
		case "/unused.txt":
			unusedHits.Add(1)
			_, _ = w.Write([]byte("payload:\n  - '+.unused.example'\n"))
		case "/cached.txt":
			cachedHits.Add(1)
			_, _ = w.Write([]byte("payload:\n  - '+.new.example'\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	cachedPath := filepath.Join(dir, "ruleset", "cached.yaml")
	if err := os.MkdirAll(filepath.Dir(cachedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachedPath, []byte("payload:\n  - '+.existing.example'\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	baseYAML := `
mixed-port: 7893
mode: rule
proxies:
  - name: "Node1"
    type: socks5
    server: 127.0.0.1
    port: 1080
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - Node1
      - DIRECT
rule-providers:
  used:
    type: http
    behavior: domain
    url: "` + srv.URL + `/used.txt"
    path: ./ruleset/used.yaml
  cached:
    type: http
    behavior: domain
    url: "` + srv.URL + `/cached.txt"
    path: ./ruleset/cached.yaml
  unused:
    type: http
    behavior: domain
    url: "` + srv.URL + `/unused.txt"
    path: ./ruleset/unused.yaml
rules:
  - RULE-SET,used,PROXY
  - RULE-SET,cached,DIRECT
  - MATCH,PROXY
`
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	c, err := NewController(Options{
		DataDir:    dir,
		Kernel:     NewStubKernel(),
		MobileMode: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := c.PrefetchRuleProviders(context.Background()); err != nil {
		t.Fatalf("PrefetchRuleProviders failed: %v", err)
	}
	if usedHits.Load() != 1 {
		t.Fatalf("expected used provider downloaded once, got %d", usedHits.Load())
	}
	if unusedHits.Load() != 0 {
		t.Fatalf("expected unused provider skipped, got %d hits", unusedHits.Load())
	}
	if cachedHits.Load() != 0 {
		t.Fatalf("expected already-cached provider skipped, got %d hits", cachedHits.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "ruleset", "used.yaml")); err != nil {
		t.Fatalf("expected ruleset/used.yaml written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ruleset", "unused.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected ruleset/unused.yaml not created, err=%v", err)
	}
}

type countingSysProxy struct {
	mockSysProxy
	ensureCalls atomic.Int32
}

func (c *countingSysProxy) EnsureApplied(host string, port int, bypass []string) (bool, error) {
	c.ensureCalls.Add(1)
	return false, nil
}

func TestMobileModeStartBackgroundAndConnectSkipDesktopLoops(t *testing.T) {
	var updateHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		updateHits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dir := t.TempDir()
	baseYAML := `
mixed-port: 7893
mode: rule
proxies:
  - name: "Node1"
    type: socks5
    server: 127.0.0.1
    port: 1080
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - Node1
      - DIRECT
rules:
  - MATCH,PROXY
`
	if err := os.WriteFile(filepath.Join(dir, "base.yaml"), []byte(baseYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	sp := &countingSysProxy{}
	c, err := NewController(Options{
		DataDir:    dir,
		Kernel:     NewStubKernel(),
		SysProxy:   sp,
		MobileMode: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.account.ClientUpdate.FeedURL = srv.URL + "/update.json"
	c.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	c.StartBackground(ctx)
	c.SetTunFD(55)
	if _, err := c.Connect(); err != nil {
		cancel()
		t.Fatalf("Connect failed: %v", err)
	}
	cancel()

	if sp.ensureCalls.Load() != 0 {
		t.Fatalf("expected desktop proxy-guard skipped in MobileMode, got %d EnsureApplied calls", sp.ensureCalls.Load())
	}
	if updateHits.Load() != 0 {
		t.Fatalf("expected post-connect update check skipped in MobileMode, got %d hits", updateHits.Load())
	}
}

