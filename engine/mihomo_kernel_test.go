//go:build with_gvisor

package engine

import (
	"path/filepath"
	"testing"

	"github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub/executor"

	"github.com/asumi39/chaka-core/overlay"
)

func TestOverlayParsesWithLiveMihomoAndTailscale(t *testing.T) {
	dataDir := t.TempDir()
	constant.SetHomeDir(dataDir)

	// Hermetic offline fixture mirroring cdn.asumi.xyz frame.asumi.yaml structure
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
    server: edge1.asumi.xyz
    port: 443
    password: "test-password"
    sni: edge1.asumi.xyz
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
    server: edge1.asumi.xyz
    port: 443
    password: "test-password"
    sni: edge1.asumi.xyz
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

func mapKeys[K comparable, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
