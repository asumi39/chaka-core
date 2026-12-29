//go:build with_gvisor

package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/adapter/outboundgroup"
	"github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub/executor"
	"github.com/metacubex/mihomo/tunnel"

	"github.com/asumi39/chaka-core/overlay"
)

func TestOverlayParsesWithLiveMihomoAndTailscale(t *testing.T) {
	dataDir := t.TempDir()
	constant.SetHomeDir(dataDir)

	// Hermetic offline fixture mirroring Chaka backend Clash YAML structure
	// (rule-providers omitted so the test never hits the network).
	const baseYAML = `
mode: rule
allow-lan: false
log-level: warning
ipv6: true
dns:
  enable: true
  ipv6: true
  enhanced-mode: fake-ip
  fake-ip-range: 198.18.0.1/16
  default-nameserver:
    - 223.5.5.5
  nameserver-policy:
    "+.ts.net":
      - "100.100.100.100"
  nameserver:
    - "https://223.5.5.5/dns-query"
tun:
  enable: false
  route-exclude-address:
    - "100.64.0.0/10"
    - "fd7a:115c:a1e0::/48"
proxies:
  - name: "🇺🇸DR-Hysteria2"
    type: hysteria2
    server: edge1.example.com
    port: 443
    password: "test-password"
    sni: edge1.example.com
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - "🇺🇸DR-Hysteria2"
      - DIRECT
rules:
  - IP-CIDR,100.64.0.0/10,DIRECT,no-resolve
  - IP-CIDR6,fd7a:115c:a1e0::/48,DIRECT,no-resolve
  - MATCH,PROXY
`

	stateDir := filepath.Join(dataDir, "tailnets", "home")
	compiled, err := overlay.Compile([]byte(baseYAML), overlay.Options{
		Mode:      "rule",
		EnableTUN: false,
		ActiveTailnet: &overlay.EmbeddedTailnet{
			ID:           "home",
			Name:         "Home",
			Driver:       "embedded",
			Hostname:     "chaka-test",
			StateDir:     stateDir,
			AcceptRoutes: true,
			SubnetRoutes: []string{"10.42.0.0/16"},
		},
	})
	if err != nil {
		t.Fatalf("overlay.Compile failed: %v", err)
	}

	cfg, err := executor.ParseWithBytes(compiled)
	if err != nil {
		t.Fatalf("mihomo executor.ParseWithBytes failed:\n%s\nerr: %v", string(compiled), err)
	}
	if _, ok := cfg.Proxies["chaka-ts-home"]; !ok {
		t.Fatalf("expected injected tailscale proxy chaka-ts-home in parsed mihomo config, got keys=%v", mapKeys(cfg.Proxies))
	}
}

func TestOverlayTUNParsesWithLiveMihomo(t *testing.T) {
	dataDir := t.TempDir()
	constant.SetHomeDir(dataDir)

	const baseYAML = `
mode: rule
allow-lan: false
log-level: warning
ipv6: true
dns:
  enable: true
  enhanced-mode: fake-ip
  fake-ip-range: 198.18.0.1/16
  default-nameserver:
    - 223.5.5.5
  nameserver:
    - "https://223.5.5.5/dns-query"
tun:
  enable: false
  route-exclude-address:
    - "100.64.0.0/10"
    - "fd7a:115c:a1e0::/48"
proxies:
  - name: "🇺🇸DR-Hysteria2"
    type: hysteria2
    server: edge1.example.com
    port: 443
    password: "test-password"
    sni: edge1.example.com
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - "🇺🇸DR-Hysteria2"
      - DIRECT
rules:
  - MATCH,PROXY
`
	compiled, err := overlay.Compile([]byte(baseYAML), overlay.Options{
		Mode:      "rule",
		EnableTUN: true,
	})
	if err != nil {
		t.Fatalf("overlay.Compile TUN failed: %v", err)
	}
	cfg, err := executor.ParseWithBytes(compiled)
	if err != nil {
		t.Fatalf("mihomo ParseWithBytes TUN failed:\n%s\nerr: %v", string(compiled), err)
	}
	tunCfg := cfg.General.Tun
	if !tunCfg.Enable || !tunCfg.AutoRoute || !tunCfg.AutoDetectInterface || len(tunCfg.DNSHijack) == 0 {
		t.Fatalf("unexpected parsed mihomo Tun config: %+v", tunCfg)
	}
}

func TestGlobalModeRoutesThroughSelectedProxyNotDirect(t *testing.T) {
	dataDir, err := os.MkdirTemp("", "ck-mihomo-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	mk, err := NewMihomoKernel(dataDir)
	if err != nil {
		t.Fatalf("NewMihomoKernel failed: %v", err)
	}
	defer func() { _ = mk.Stop() }()

	const baseYAML = `
mixed-port: 0
allow-lan: false
log-level: warning
mode: rule
dns:
  enable: true
  listen: 127.0.0.1:0
  enhanced-mode: fake-ip
  fake-ip-range: 198.18.0.1/16
  default-nameserver:
    - 223.5.5.5
  nameserver:
    - "https://223.5.5.5/dns-query"
tun:
  enable: false
proxies:
  - name: "🇺🇸DR-Hysteria2"
    type: hysteria2
    server: edge1.example.com
    port: 443
    password: "test-password"
    sni: edge1.example.com
  - name: "🇯🇵DR-Hysteria2"
    type: hysteria2
    server: edge2.example.com
    port: 443
    password: "test-password"
    sni: edge2.example.com
proxy-groups:
  - name: PROXY
    type: select
    proxies:
      - "🇺🇸DR-Hysteria2"
      - "🇯🇵DR-Hysteria2"
      - DIRECT
rules:
  - MATCH,PROXY
`
	compiled, err := overlay.Compile([]byte(baseYAML), overlay.Options{
		Mode:      "global",
		EnableTUN: false,
	})
	if err != nil {
		t.Fatalf("overlay.Compile failed: %v", err)
	}
	// Avoid mihomo's unsynchronized dns.ReCreateServer UDP/TCP listener goroutines racing
	// with immediate defer mk.Stop() under -race (mihomo skips binding when port is 0).
	compiled = bytes.ReplaceAll(compiled, []byte("127.0.0.1:1053"), []byte("127.0.0.1:0"))
	if err := mk.Start(compiled); err != nil {
		t.Fatalf("mk.Start failed: %v", err)
	}
	if err := mk.SelectProxy("PROXY", "🇯🇵DR-Hysteria2"); err != nil {
		t.Fatalf("SelectProxy PROXY failed: %v", err)
	}

	globalRaw, ok := tunnel.Proxies()["GLOBAL"]
	if !ok {
		t.Fatalf("expected GLOBAL proxy group in live mihomo tunnel")
	}
	sel, ok := globalRaw.(*adapter.Proxy).ProxyAdapter.(*outboundgroup.Selector)
	if !ok {
		t.Fatalf("expected GLOBAL to be a Selector group, got %T", globalRaw)
	}
	if got := sel.Now(); got != "PROXY" {
		t.Fatalf("expected GLOBAL to default to PROXY, got %q", got)
	}
	// Unwrap hop-by-hop (GLOBAL -> PROXY -> 🇯🇵DR-Hysteria2) to verify terminal outbound.
	cur := globalRaw
	for i := 0; i < 4; i++ {
		next := cur.Unwrap(nil, true)
		if next == nil || next == cur {
			break
		}
		cur = next
	}
	if cur.Name() != "🇯🇵DR-Hysteria2" {
		t.Fatalf("expected GLOBAL chain to resolve to 🇯🇵DR-Hysteria2 (not DIRECT), got %q", cur.Name())
	}
}

func mapKeys[K comparable, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
