package overlay

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const sampleBaseYAML = `
mode: rule
external-controller: '0.0.0.0:9090'
dns:
  enable: true
  nameserver-policy:
    "+.ts.net":
      - "100.100.100.100"
    "+.example.com":
      - "https://223.5.5.5/dns-query"
tun:
  enable: false
  route-exclude-address:
    - "100.64.0.0/10"
    - "fd7a:115c:a1e0::/48"
    - "192.168.0.0/16"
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
  - PROCESS-NAME,WeChat,DIRECT
  - IP-CIDR,100.64.0.0/10,DIRECT,no-resolve
  - IP-CIDR6,fd7a:115c:a1e0::/48,DIRECT,no-resolve
  - RULE-SET,service-domain,DIRECT
  - MATCH,PROXY
`

type parsedCfg struct {
	Mode               string `yaml:"mode"`
	Port               int    `yaml:"port"`
	SocksPort          int    `yaml:"socks-port"`
	MixedPort          int    `yaml:"mixed-port"`
	AllowLAN           *bool  `yaml:"allow-lan"`
	ExternalController string `yaml:"external-controller"`
	DNS                struct {
		Enable           bool                `yaml:"enable"`
		Listen           string              `yaml:"listen"`
		NameserverPolicy map[string][]string `yaml:"nameserver-policy"`
	} `yaml:"dns"`
	TUN struct {
		Enable              bool     `yaml:"enable"`
		Stack               string   `yaml:"stack"`
		AutoRoute           bool     `yaml:"auto-route"`
		AutoDetectInterface bool     `yaml:"auto-detect-interface"`
		StrictRoute         bool     `yaml:"strict-route"`
		DNSHijack           []string `yaml:"dns-hijack"`
		RouteExcludeAddress []string `yaml:"route-exclude-address"`
	} `yaml:"tun"`
	Proxies     []map[string]any `yaml:"proxies"`
	ProxyGroups []struct {
		Name    string   `yaml:"name"`
		Type    string   `yaml:"type"`
		Proxies []string `yaml:"proxies"`
	} `yaml:"proxy-groups"`
	Rules []string `yaml:"rules"`
}

func decode(t *testing.T, b []byte) parsedCfg {
	t.Helper()
	var cfg parsedCfg
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		t.Fatalf("unmarshal overlay output: %v\n%s", err, string(b))
	}
	return cfg
}

func TestCompileOffAndSystemModesPreserveBypass(t *testing.T) {
	cases := []struct {
		name string
		ts   *EmbeddedTailnet
	}{
		{name: "off", ts: nil},
		{name: "system", ts: &EmbeddedTailnet{ID: "sys1", Name: "Work", Driver: "system"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Compile([]byte(sampleBaseYAML), Options{
				Mode:           "rule",
				EnableTUN:      true,
				ControllerAddr: "127.0.0.1:19090",
				ActiveTailnet:  tc.ts,
			})
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			cfg := decode(t, out)

			if !cfg.TUN.Enable {
				t.Fatalf("expected tun.enable=true")
			}
			if cfg.TUN.Stack != "mixed" || !cfg.TUN.AutoRoute || !cfg.TUN.AutoDetectInterface || len(cfg.TUN.DNSHijack) == 0 {
				t.Fatalf("expected full TUN routing keys when EnableTUN=true, got %+v", cfg.TUN)
			}
			if cfg.ExternalController != "127.0.0.1:19090" {
				t.Fatalf("unexpected controller: %s", cfg.ExternalController)
			}
			if !slices.Contains(cfg.TUN.RouteExcludeAddress, TailscaleCGNATv4) ||
				!slices.Contains(cfg.TUN.RouteExcludeAddress, TailscaleCGNATv6) {
				t.Fatalf("expected tailscale CIDRs kept in route-exclude-address, got %v", cfg.TUN.RouteExcludeAddress)
			}
			if got := cfg.DNS.NameserverPolicy[TailscaleDomainPolicyKey]; !slices.Equal(got, []string{TailscaleMagicDNS}) {
				t.Fatalf("expected +.ts.net -> 100.100.100.100, got %v", got)
			}
			if len(cfg.Proxies) != 1 {
				t.Fatalf("expected no tailscale proxy injected, got %d", len(cfg.Proxies))
			}
			if !slices.Contains(cfg.Rules, "IP-CIDR,100.64.0.0/10,DIRECT,no-resolve") {
				t.Fatalf("expected CGNAT v4 DIRECT rule, got %v", cfg.Rules)
			}
			if !slices.Contains(cfg.Rules, "PROCESS-NAME,WeChat,DIRECT") || !slices.Contains(cfg.Rules, "RULE-SET,service-domain,DIRECT") {
				t.Fatalf("non-tailscale rules must stay intact: %v", cfg.Rules)
			}
		})
	}
}

func TestCompileEmbeddedTailnetRewritesAndRecompilesCleanly(t *testing.T) {
	ts := &EmbeddedTailnet{
		ID:                     "home",
		Name:                   "Home",
		Driver:                 "embedded",
		Hostname:               "chaka-mac",
		ControlURL:             "https://hs.example.com",
		StateDir:               "/tmp/chaka/tailnets/home",
		AcceptRoutes:           true,
		ExitNode:               "100.64.0.9",
		ExitNodeAllowLanAccess: true,
		SubnetRoutes:           []string{"10.42.0.0/16", "fd00:42::/64"},
	}

	first, err := Compile([]byte(sampleBaseYAML), Options{
		Mode:          "global",
		EnableTUN:     true,
		ActiveTailnet: ts,
	})
	if err != nil {
		t.Fatalf("Compile embedded failed: %v", err)
	}
	cfg := decode(t, first)
	wantName := "chaka-ts-home"

	if cfg.Mode != "global" {
		t.Fatalf("expected mode=global, got %s", cfg.Mode)
	}
	if slices.Contains(cfg.TUN.RouteExcludeAddress, TailscaleCGNATv4) ||
		slices.Contains(cfg.TUN.RouteExcludeAddress, TailscaleCGNATv6) {
		t.Fatalf("expected tailscale CIDRs removed from route-exclude-address, got %v", cfg.TUN.RouteExcludeAddress)
	}
	if !slices.Contains(cfg.TUN.RouteExcludeAddress, "192.168.0.0/16") {
		t.Fatalf("expected unrelated exclude CIDR preserved, got %v", cfg.TUN.RouteExcludeAddress)
	}
	if got := cfg.DNS.NameserverPolicy[TailscaleDomainPolicyKey]; !slices.Equal(got, []string{"ts://" + wantName}) {
		t.Fatalf("expected +.ts.net -> ts://%s, got %v", wantName, got)
	}
	if got := cfg.DNS.NameserverPolicy["+.example.com"]; !slices.Equal(got, []string{"https://223.5.5.5/dns-query"}) {
		t.Fatalf("unrelated DNS policy changed: %v", got)
	}

	if len(cfg.Proxies) != 2 {
		t.Fatalf("expected 2 proxies (base + embedded ts), got %d", len(cfg.Proxies))
	}
	tsProxy := cfg.Proxies[1]
	if tsProxy["name"] != wantName || tsProxy["type"] != "tailscale" {
		t.Fatalf("unexpected tailscale proxy: %v", tsProxy)
	}
	if tsProxy["control-url"] != "https://hs.example.com" || tsProxy["exit-node"] != "100.64.0.9" {
		t.Fatalf("missing headscale/exit-node fields: %v", tsProxy)
	}

	if !slices.Contains(cfg.Rules, "IP-CIDR,100.64.0.0/10,"+wantName+",no-resolve") ||
		!slices.Contains(cfg.Rules, "IP-CIDR6,fd7a:115c:a1e0::/48,"+wantName+",no-resolve") ||
		!slices.Contains(cfg.Rules, "DOMAIN-SUFFIX,ts.net,"+wantName) ||
		!slices.Contains(cfg.Rules, "IP-CIDR,10.42.0.0/16,"+wantName+",no-resolve") ||
		!slices.Contains(cfg.Rules, "IP-CIDR6,fd00:42::/64,"+wantName+",no-resolve") {
		t.Fatalf("expected rewritten tailnet rules, got %v", cfg.Rules)
	}

	matchIdx := slices.Index(cfg.Rules, "MATCH,PROXY")
	suffixIdx := slices.Index(cfg.Rules, "DOMAIN-SUFFIX,ts.net,"+wantName)
	if matchIdx < 0 || suffixIdx < 0 || suffixIdx > matchIdx {
		t.Fatalf("expected ts.net rule before MATCH, got %v", cfg.Rules)
	}

	// Recompiling back to off must cleanly restore bypass rules and remove injected entries.
	restored, err := Compile(first, Options{Mode: "rule", EnableTUN: false, ActiveTailnet: nil})
	if err != nil {
		t.Fatalf("Compile restore failed: %v", err)
	}
	rcfg := decode(t, restored)
	if len(rcfg.Proxies) != 1 {
		t.Fatalf("expected stale tailscale proxy removed, got %v", rcfg.Proxies)
	}
	if !slices.Contains(rcfg.TUN.RouteExcludeAddress, TailscaleCGNATv4) {
		t.Fatalf("expected CGNAT v4 restored in route-exclude-address, got %v", rcfg.TUN.RouteExcludeAddress)
	}
	for _, r := range rcfg.Rules {
		if strings.Contains(r, DefaultTailscaleProxyPrefix) {
			t.Fatalf("stale injected rule remained: %s", r)
		}
	}
	if !slices.Contains(rcfg.Rules, "IP-CIDR,100.64.0.0/10,DIRECT,no-resolve") {
		t.Fatalf("expected CGNAT v4 DIRECT restored, got %v", rcfg.Rules)
	}
}

func TestCompileDesktopPortAndLoopbackHardening(t *testing.T) {
	base := `
port: 7890
socks-port: 7891
mixed-port: 7893
allow-lan: true
mode: rule
dns:
  enable: false
  listen: 0.0.0.0:1053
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
  - MATCH,PROXY
`
	out, err := Compile([]byte(base), Options{
		Mode:      "rule",
		MixedPort: 7893,
		EnableTUN: true,
	})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	cfg := decode(t, out)
	if cfg.MixedPort != 7893 {
		t.Fatalf("expected mixed-port=7893, got %d", cfg.MixedPort)
	}
	if cfg.Port != 0 || cfg.SocksPort != 0 {
		t.Fatalf("expected legacy port and socks-port removed, got port=%d socks=%d", cfg.Port, cfg.SocksPort)
	}
	if cfg.AllowLAN == nil || *cfg.AllowLAN {
		t.Fatalf("expected allow-lan=false, got %v", cfg.AllowLAN)
	}
	if !cfg.DNS.Enable || cfg.DNS.Listen != "127.0.0.1:1053" {
		t.Fatalf("expected dns loopback listen, got %+v", cfg.DNS)
	}
	if !slices.Contains(cfg.TUN.RouteExcludeAddress, "127.0.0.0/8") ||
		!slices.Contains(cfg.TUN.RouteExcludeAddress, "169.254.0.0/16") {
		t.Fatalf("expected local safety excludes, got %v", cfg.TUN.RouteExcludeAddress)
	}
	foundGlobal := false
	for _, g := range cfg.ProxyGroups {
		if g.Name == "GLOBAL" {
			foundGlobal = true
			if g.Type != "select" || len(g.Proxies) == 0 || g.Proxies[0] != "PROXY" {
				t.Fatalf("expected GLOBAL group defaulting to PROXY, got %+v", g)
			}
		}
	}
	if !foundGlobal {
		t.Fatalf("expected overlay to inject GLOBAL proxy group, got %+v", cfg.ProxyGroups)
	}
}

func TestCompileMobileTunFDInvariant(t *testing.T) {
	ts := &EmbeddedTailnet{
		ID:           "mob1",
		Name:         "Personal",
		Driver:       "embedded",
		StateDir:     "/data/user/0/xyz.asumi.chaka/files/tailnets/mob1",
		AcceptRoutes: true,
		SubnetRoutes: []string{"10.20.0.0/16"},
	}

	offYAML, err := Compile([]byte(sampleBaseYAML), Options{
		Mode:      "rule",
		MixedPort: 7893,
		EnableTUN: true,
		TunFD:     42,
	})
	if err != nil {
		t.Fatalf("Compile mobile off failed: %v", err)
	}
	onYAML, err := Compile([]byte(sampleBaseYAML), Options{
		Mode:          "rule",
		MixedPort:     7893,
		EnableTUN:     true,
		TunFD:         42,
		ActiveTailnet: ts,
	})
	if err != nil {
		t.Fatalf("Compile mobile embedded failed: %v", err)
	}

	extractTUN := func(b []byte) string {
		var raw struct {
			TUN map[string]any `yaml:"tun"`
		}
		if err := yaml.Unmarshal(b, &raw); err != nil {
			t.Fatalf("unmarshal tun: %v", err)
		}
		out, err := yaml.Marshal(raw.TUN)
		if err != nil {
			t.Fatalf("marshal tun: %v", err)
		}
		return string(out)
	}

	tunOff := extractTUN(offYAML)
	tunOn := extractTUN(onYAML)
	if tunOff != tunOn {
		t.Fatalf("tun block must remain invariant across tailnet toggles:\nOFF:\n%s\nON:\n%s", tunOff, tunOn)
	}
	var m map[string]any
	if err := yaml.Unmarshal([]byte(tunOff), &m); err != nil {
		t.Fatalf("unmarshal tun map: %v", err)
	}
	if m["file-descriptor"] != 42 || m["stack"] != "gvisor" || m["mtu"] != 9000 || m["auto-route"] != false || m["auto-detect-interface"] != false {
		t.Fatalf("unexpected mobile tun config: %#v", m)
	}
	if m["recvmsgx"] != false || m["sendmsgx"] != false || m["processors-per-channel"] != 1 {
		t.Fatalf("expected sandbox-safe low-memory mobile tun flags, got %#v", m)
	}
	if _, hasExclude := m["route-exclude-address"]; hasExclude {
		t.Fatalf("expected route-exclude-address removed in mobile FD mode, got %#v", m)
	}

	// Non-TUN sections must still rewrite normally when Tailnet is enabled.
	cfgOn := decode(t, onYAML)
	wantName := "chaka-ts-mob1"
	if got := cfgOn.DNS.NameserverPolicy[TailscaleDomainPolicyKey]; !slices.Equal(got, []string{"ts://" + wantName}) {
		t.Fatalf("expected +.ts.net -> ts://%s, got %v", wantName, got)
	}
	if !slices.Contains(cfgOn.Rules, "DOMAIN-SUFFIX,ts.net,"+wantName) ||
		!slices.Contains(cfgOn.Rules, "IP-CIDR,10.20.0.0/16,"+wantName+",no-resolve") {
		t.Fatalf("expected tailnet rules injected in mobile FD mode, got %v", cfgOn.Rules)
	}

	iosYAML, err := Compile([]byte(sampleBaseYAML), Options{
		Mode:      "rule",
		MixedPort: 7893,
		EnableTUN: true,
		TunFD:     42,
		TunMTU:    4064,
	})
	if err != nil {
		t.Fatalf("Compile mobile explicit TunMTU failed: %v", err)
	}
	var iosMap map[string]any
	if err := yaml.Unmarshal([]byte(extractTUN(iosYAML)), &iosMap); err != nil {
		t.Fatalf("unmarshal ios tun map: %v", err)
	}
	if iosMap["mtu"] != 4064 {
		t.Fatalf("expected explicit mtu 4064, got %#v", iosMap["mtu"])
	}
}

func TestCompileMobilePrunesUnusedRuleProviders(t *testing.T) {
	base := `
mode: rule
dns:
  enable: true
  nameserver-policy:
    "rule-set:dns-only,dns-second":
      - "https://223.5.5.5/dns-query"
  fake-ip-filter:
    - "rule-set:filter-only"
sniffer:
  enable: true
  skip-domain:
    - "rule-set:sniff-only"
tun:
  enable: false
  route-exclude-address-set:
    - "tun-only"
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
  used-direct:
    type: http
    behavior: domain
    url: "https://example.com/used-direct.txt"
    path: ./ruleset/used-direct.yaml
  used-compound:
    type: http
    behavior: domain
    url: "https://example.com/used-compound.txt"
    path: ./ruleset/used-compound.yaml
  used-subrule:
    type: http
    behavior: domain
    url: "https://example.com/used-subrule.txt"
    path: ./ruleset/used-subrule.yaml
  dns-only:
    type: http
    behavior: domain
    url: "https://example.com/dns-only.txt"
    path: ./ruleset/dns-only.yaml
  dns-second:
    type: http
    behavior: domain
    url: "https://example.com/dns-second.txt"
    path: ./ruleset/dns-second.yaml
  filter-only:
    type: http
    behavior: domain
    url: "https://example.com/filter-only.txt"
    path: ./ruleset/filter-only.yaml
  sniff-only:
    type: http
    behavior: domain
    url: "https://example.com/sniff-only.txt"
    path: ./ruleset/sniff-only.yaml
  tun-only:
    type: http
    behavior: ipcidr
    url: "https://example.com/tun-only.txt"
    path: ./ruleset/tun-only.yaml
  unused-reject:
    type: http
    behavior: domain
    url: "https://example.com/unused-reject.txt"
    path: ./ruleset/unused-reject.yaml
  unused-gfw:
    type: http
    behavior: domain
    url: "https://example.com/unused-gfw.txt"
    path: ./ruleset/unused-gfw.yaml
sub-rules:
  extra:
    - RULE-SET,used-subrule,DIRECT
rules:
  - RULE-SET,used-direct,DIRECT
  - AND,((RULE-SET,used-compound),(NETWORK,TCP)),PROXY
  - SUB-RULE,(NETWORK,UDP),extra
  - MATCH,PROXY
`
	desktopOut, err := Compile([]byte(base), Options{Mode: "rule", EnableTUN: true})
	if err != nil {
		t.Fatalf("Compile desktop failed: %v", err)
	}
	var desktopDoc struct {
		RuleProviders map[string]any `yaml:"rule-providers"`
	}
	if err := yaml.Unmarshal(desktopOut, &desktopDoc); err != nil {
		t.Fatalf("unmarshal desktop: %v", err)
	}
	if _, ok := desktopDoc.RuleProviders["unused-reject"]; !ok {
		t.Fatalf("desktop mode must preserve all rule-providers, got %v", desktopDoc.RuleProviders)
	}

	mobileOut, err := Compile([]byte(base), Options{Mode: "rule", EnableTUN: true, TunFD: 9})
	if err != nil {
		t.Fatalf("Compile mobile failed: %v", err)
	}
	var mobileDoc struct {
		RuleProviders map[string]any `yaml:"rule-providers"`
	}
	if err := yaml.Unmarshal(mobileOut, &mobileDoc); err != nil {
		t.Fatalf("unmarshal mobile: %v", err)
	}
	for _, want := range []string{
		"used-direct",
		"used-compound",
		"used-subrule",
		"dns-only",
		"dns-second",
		"filter-only",
		"sniff-only",
	} {
		if _, ok := mobileDoc.RuleProviders[want]; !ok {
			t.Fatalf("expected referenced provider %q retained in mobile mode, got %v", want, mobileDoc.RuleProviders)
		}
	}
	for _, drop := range []string{"unused-reject", "unused-gfw"} {
		if _, ok := mobileDoc.RuleProviders[drop]; ok {
			t.Fatalf("expected unreferenced provider %q pruned in mobile mode", drop)
		}
	}
}

func TestCompileTunFakeIPFilterAndSniffer(t *testing.T) {
	baseWithCustomFilter := strings.Replace(sampleBaseYAML, "  enable: true\n", "  enable: true\n  fake-ip-filter:\n    - \"+.custom.internal\"\n", 1)
	out, err := Compile([]byte(baseWithCustomFilter), Options{
		Mode:      "rule",
		EnableTUN: true,
	})
	if err != nil {
		t.Fatalf("Compile TUN failed: %v", err)
	}

	var doc struct {
		DNS struct {
			FakeIPFilter []string `yaml:"fake-ip-filter"`
		} `yaml:"dns"`
		Sniffer struct {
			Enable          bool `yaml:"enable"`
			ForceDNSMapping bool `yaml:"force-dns-mapping"`
			ParsePureIP     bool `yaml:"parse-pure-ip"`
		} `yaml:"sniffer"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	for _, want := range []string{
		"+.custom.internal",
		"dns.msftncsi.com",
		"www.msftconnecttest.com",
		"+.steampowered.com",
		"+.epicgames.com",
		"*.lan",
	} {
		if !slices.Contains(doc.DNS.FakeIPFilter, want) {
			t.Fatalf("expected fake-ip-filter to contain %q, got %v", want, doc.DNS.FakeIPFilter)
		}
	}
	if !doc.Sniffer.Enable || !doc.Sniffer.ForceDNSMapping || !doc.Sniffer.ParsePureIP {
		t.Fatalf("expected default sniffer injected, got %+v", doc.Sniffer)
	}

	// Respect whitelist and rule modes without injecting blacklist entries.
	for _, mode := range []string{"whitelist", "rule"} {
		baseMode := strings.Replace(sampleBaseYAML, "  enable: true\n", "  enable: true\n  fake-ip-filter-mode: "+mode+"\n  fake-ip-filter:\n    - \"only.example\"\n", 1)
		modeOut, err := Compile([]byte(baseMode), Options{Mode: "rule", EnableTUN: true})
		if err != nil {
			t.Fatalf("Compile mode %s failed: %v", mode, err)
		}
		var modeDoc struct {
			DNS struct {
				FakeIPFilter []string `yaml:"fake-ip-filter"`
			} `yaml:"dns"`
		}
		if err := yaml.Unmarshal(modeOut, &modeDoc); err != nil {
			t.Fatalf("unmarshal mode %s failed: %v", mode, err)
		}
		if !slices.Equal(modeDoc.DNS.FakeIPFilter, []string{"only.example"}) {
			t.Fatalf("expected fake-ip-filter untouched in %s mode, got %v", mode, modeDoc.DNS.FakeIPFilter)
		}
	}

	// Preserve existing sniffer block untouched.
	baseWithSniffer := sampleBaseYAML + "\nsniffer:\n  enable: false\n"
	snifferOut, err := Compile([]byte(baseWithSniffer), Options{Mode: "rule", EnableTUN: true})
	if err != nil {
		t.Fatalf("Compile custom sniffer failed: %v", err)
	}
	var snifferDoc struct {
		Sniffer struct {
			Enable bool `yaml:"enable"`
		} `yaml:"sniffer"`
	}
	if err := yaml.Unmarshal(snifferOut, &snifferDoc); err != nil {
		t.Fatalf("unmarshal custom sniffer failed: %v", err)
	}
	if snifferDoc.Sniffer.Enable {
		t.Fatalf("expected existing sniffer enable=false to be preserved")
	}
}

func TestCompileMobileFDOverlayOptimizations(t *testing.T) {
	base := `
mode: rule
log-level: info
external-controller: '0.0.0.0:9090'
external-ui: ui
dns:
  enable: true
  listen: 0.0.0.0:1053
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
	out, err := Compile([]byte(base), Options{
		Mode:      "rule",
		MixedPort: 7893,
		EnableTUN: true,
		TunFD:     12,
	})
	if err != nil {
		t.Fatalf("Compile mobile FD failed: %v", err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if _, ok := doc["external-controller"]; ok {
		t.Fatalf("expected external-controller removed when ControllerAddr is empty, got %#v", doc["external-controller"])
	}
	if _, ok := doc["external-ui"]; ok {
		t.Fatalf("expected external-ui removed when ControllerAddr is empty, got %#v", doc["external-ui"])
	}
	if doc["log-level"] != "error" {
		t.Fatalf("expected log-level=error in mobile FD mode, got %#v", doc["log-level"])
	}
	dnsMap, _ := doc["dns"].(map[string]any)
	if _, ok := dnsMap["listen"]; ok {
		t.Fatalf("expected dns.listen removed in mobile FD mode, got %#v", dnsMap["listen"])
	}

	// Explicit ControllerAddr must still be preserved when provided.
	outWithCtrl, err := Compile([]byte(base), Options{
		Mode:           "rule",
		MixedPort:      7893,
		EnableTUN:      true,
		TunFD:          12,
		ControllerAddr: "127.0.0.1:9091",
	})
	if err != nil {
		t.Fatalf("Compile mobile FD with controller failed: %v", err)
	}
	var docWithCtrl map[string]any
	if err := yaml.Unmarshal(outWithCtrl, &docWithCtrl); err != nil {
		t.Fatalf("unmarshal with controller failed: %v", err)
	}
	if docWithCtrl["external-controller"] != "127.0.0.1:9091" {
		t.Fatalf("expected explicit external-controller preserved, got %#v", docWithCtrl["external-controller"])
	}
}

func TestCompileDisableProcessMatch(t *testing.T) {
	base := `
mode: rule
dns:
  enable: true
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
sub-rules:
  extra:
    - PROCESS-PATH,/usr/bin/foo,DIRECT
    - PROCESS-NAME-WILDCARD,WeChat*,DIRECT
    - DOMAIN-SUFFIX,example.com,DIRECT
rules:
  - RULE-SET,applications,DIRECT
  - PROCESS-NAME,WeChat,DIRECT
  - PROCESS-PATH,/Applications/App.app,DIRECT
  - PROCESS-NAME-REGEX,^foo.*,DIRECT
  - PROCESS-PATH-REGEX,^/opt/.*,DIRECT
  - PROCESS-NAME-WILDCARD,*bar,DIRECT
  - PROCESS-PATH-WILDCARD,/var/*,DIRECT
  - UID,501,DIRECT
  - DOMAIN,example.org,DIRECT
  - IP-CIDR,100.64.0.0/10,DIRECT,no-resolve
  - MATCH,PROXY
`
	out, err := Compile([]byte(base), Options{
		Mode:                "rule",
		EnableTUN:           true,
		TunFD:               15,
		DisableProcessMatch: true,
	})
	if err != nil {
		t.Fatalf("Compile DisableProcessMatch failed: %v", err)
	}
	var doc struct {
		FindProcessMode string              `yaml:"find-process-mode"`
		Rules           []string            `yaml:"rules"`
		SubRules        map[string][]string `yaml:"sub-rules"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if doc.FindProcessMode != "off" {
		t.Fatalf("expected find-process-mode=off, got %q", doc.FindProcessMode)
	}
	wantRules := []string{
		"RULE-SET,applications,DIRECT",
		"DOMAIN,example.org,DIRECT",
		"IP-CIDR,100.64.0.0/10,DIRECT,no-resolve",
		"MATCH,PROXY",
	}
	if !slices.Equal(doc.Rules, wantRules) {
		t.Fatalf("unexpected rules:\ngot:  %v\nwant: %v", doc.Rules, wantRules)
	}
	wantSub := []string{"DOMAIN-SUFFIX,example.com,DIRECT"}
	if !slices.Equal(doc.SubRules["extra"], wantSub) {
		t.Fatalf("unexpected sub-rules:\ngot:  %v\nwant: %v", doc.SubRules["extra"], wantSub)
	}
}

func TestCompileMobileSanitizesBackgroundWork(t *testing.T) {
	base := `
mode: rule
log-level: info
tcp-concurrent: true
geo-auto-update: true
redir-port: 7892
tproxy-port: 7894
ntp:
  enable: true
  server: time.apple.com
profile:
  store-selected: true
  store-fake-ip: true
sniffer:
  enable: true
  parse-pure-ip: true
  force-dns-mapping: true
proxies:
  - name: node-a
    type: ss
    server: a.example.com
    port: 443
proxy-groups:
  - name: PROXY
    type: select
    proxies: [node-a, DIRECT]
    interval: 300
  - name: AUTO
    type: url-test
    proxies: [node-a]
    url: https://www.gstatic.com/generate_204
    interval: 300
    lazy: false
proxy-providers:
  prov:
    type: http
    url: https://example.com/sub.yaml
    interval: 3600
    health-check:
      enable: true
      interval: 300
      lazy: false
rule-providers:
  service-domain:
    type: http
    behavior: domain
    url: https://example.com/rules.mrs
    interval: 3600
rules:
  - RULE-SET,service-domain,DIRECT
  - MATCH,PROXY
`
	out, err := Compile([]byte(base), Options{Mode: "rule", EnableTUN: true, TunFD: 15})
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	var doc struct {
		LogLevel       string `yaml:"log-level"`
		TCPConcurrent  *bool  `yaml:"tcp-concurrent"`
		GeoAutoUpdate  *bool  `yaml:"geo-auto-update"`
		GeodataLoader  string `yaml:"geodata-loader"`
		RedirPort      int    `yaml:"redir-port"`
		TProxyPort     int    `yaml:"tproxy-port"`
		NTP            struct {
			Enable *bool `yaml:"enable"`
		} `yaml:"ntp"`
		Profile struct {
			StoreSelected *bool `yaml:"store-selected"`
			StoreFakeIP   *bool `yaml:"store-fake-ip"`
		} `yaml:"profile"`
		Sniffer struct {
			ParsePureIP     *bool `yaml:"parse-pure-ip"`
			ForceDNSMapping *bool `yaml:"force-dns-mapping"`
		} `yaml:"sniffer"`
		Groups []struct {
			Name     string `yaml:"name"`
			Interval int    `yaml:"interval"`
			Lazy     *bool  `yaml:"lazy"`
		} `yaml:"proxy-groups"`
		ProxyProviders map[string]struct {
			Interval    int `yaml:"interval"`
			HealthCheck struct {
				Interval int   `yaml:"interval"`
				Lazy     *bool `yaml:"lazy"`
			} `yaml:"health-check"`
		} `yaml:"proxy-providers"`
		RuleProviders map[string]struct {
			Interval int `yaml:"interval"`
		} `yaml:"rule-providers"`
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if doc.LogLevel != "error" || doc.TCPConcurrent == nil || *doc.TCPConcurrent {
		t.Fatalf("log/tcp not sanitized: %q %v", doc.LogLevel, doc.TCPConcurrent)
	}
	if doc.GeoAutoUpdate == nil || *doc.GeoAutoUpdate || doc.GeodataLoader != "memconservative" {
		t.Fatalf("geo not sanitized: %v %q", doc.GeoAutoUpdate, doc.GeodataLoader)
	}
	if doc.RedirPort != 0 || doc.TProxyPort != 0 || doc.NTP.Enable == nil || *doc.NTP.Enable {
		t.Fatalf("unused listeners/ntp not disabled: redir=%d tproxy=%d ntp=%v", doc.RedirPort, doc.TProxyPort, doc.NTP.Enable)
	}
	if doc.Profile.StoreSelected == nil || *doc.Profile.StoreSelected ||
		doc.Profile.StoreFakeIP == nil || *doc.Profile.StoreFakeIP {
		t.Fatalf("profile persistence not disabled")
	}
	if doc.Sniffer.ParsePureIP == nil || *doc.Sniffer.ParsePureIP ||
		doc.Sniffer.ForceDNSMapping == nil || *doc.Sniffer.ForceDNSMapping {
		t.Fatalf("sniffer not tamed")
	}
	for _, g := range doc.Groups {
		if g.Name == "PROXY" && g.Interval != 0 {
			t.Fatalf("select group interval not stripped: %+v", g)
		}
		if g.Name == "AUTO" && (g.Interval < 900 || g.Lazy == nil || !*g.Lazy) {
			t.Fatalf("url-test group not lazy/900: %+v", g)
		}
	}
	pp := doc.ProxyProviders["prov"]
	if pp.Interval < 86400 || pp.HealthCheck.Interval < 900 || pp.HealthCheck.Lazy == nil || !*pp.HealthCheck.Lazy {
		t.Fatalf("proxy provider not sanitized: %+v", pp)
	}
	if doc.RuleProviders["service-domain"].Interval < 86400 {
		t.Fatalf("rule provider interval not raised: %+v", doc.RuleProviders)
	}
}
