package engine

import (
	"os"
	"path/filepath"
	"strings"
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
