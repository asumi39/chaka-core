// Package overlay compiles a deterministic runtime mihomo YAML config from
// the backend's base subscription YAML without altering the template.
package overlay

import (
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultTailscaleProxyPrefix = "chaka-ts-"
	TailscaleCGNATv4            = "100.64.0.0/10"
	TailscaleCGNATv6            = "fd7a:115c:a1e0::/48"
	TailscaleMagicDNS           = "100.100.100.100"
	TailscaleDomainPolicyKey    = "+.ts.net"
)

// EmbeddedTailnet describes the single active embedded tsnet profile to inject.
type EmbeddedTailnet struct {
	ID                     string
	Name                   string
	Driver                 string // "embedded" | "system"
	Hostname               string
	AuthKey                string
	ControlURL             string
	StateDir               string
	AcceptRoutes           bool
	ExitNode               string
	ExitNodeAllowLanAccess bool
	SubnetRoutes           []string
	Ephemeral              bool
}

// Options controls deterministic overlay compilation.
type Options struct {
	Mode                string // "rule" | "global"
	MixedPort           int
	EnableTUN           bool
	TunFD               int // > 0 for Android/iOS VpnService/NEPacketTunnelProvider FD handoff
	TunMTU              int // Optional MTU override for mobile FD handoff (defaults to 4064 on iOS, 9000 elsewhere)
	ControllerAddr      string
	DisableProcessMatch bool // Sets find-process-mode: off and strips PROCESS-*/UID rules where OS sandboxing forbids process inspection
	ActiveTailnet       *EmbeddedTailnet
}

// ProxyName returns the canonical mihomo proxy name for an embedded Tailnet.
func ProxyName(id string) string {
	clean := strings.TrimSpace(id)
	if clean == "" {
		clean = "default"
	}
	return DefaultTailscaleProxyPrefix + clean
}

// Compile applies Chaka runtime overrides onto a base asumi.yaml document
// while preserving top-level key order via yaml.Node.
func Compile(baseYAML []byte, opts Options) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(baseYAML, &doc); err != nil {
		return nil, fmt.Errorf("overlay: parse base yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("overlay: expected YAML mapping document")
	}
	root := doc.Content[0]

	mobileFD := opts.EnableTUN && opts.TunFD > 0
	disableProcessMatch := opts.DisableProcessMatch || (mobileFD && runtime.GOOS == "ios")

	if opts.Mode == "rule" || opts.Mode == "global" {
		setMapScalar(root, "mode", opts.Mode)
	}
	if opts.MixedPort > 0 {
		setMapScalarTag(root, "mixed-port", "!!int", fmt.Sprintf("%d", opts.MixedPort))
		// Remove legacy split ports so HTTP/HTTPS/SOCKS5 all share the unified mixed-port.
		removeMapKeys(root, "port", "socks-port")
	}
	// Desktop client overlays bind strictly to loopback to prevent LAN exposure and firewall prompts.
	setMapScalarTag(root, "allow-lan", "!!bool", "false")
	if opts.ControllerAddr != "" {
		setMapScalar(root, "external-controller", opts.ControllerAddr)
	} else if mobileFD {
		removeMapKeys(root,
			"external-controller",
			"external-controller-tls",
			"external-controller-unix",
			"external-controller-pipe",
			"external-ui",
			"external-ui-url",
			"external-ui-name",
			"external-doh-server",
		)
	}
	if mobileFD {
		// Suppress per-connection logging into OS logd; mlog.Subscribe still receives
		// all events for startup verification.
		setMapScalar(root, "log-level", "error")
		sanitizeMobileConfig(root)
	}
	if disableProcessMatch {
		setMapScalar(root, "find-process-mode", "off")
	}

	embeddedActive := opts.ActiveTailnet != nil && opts.ActiveTailnet.Driver == "embedded"
	tsProxyName := ""
	if embeddedActive {
		tsProxyName = ProxyName(opts.ActiveTailnet.ID)
	}

	// 1. TUN section
	tunNode := ensureMapMapping(root, "tun")
	if mobileFD {
		// Mobile FD handoff mode (Android VpnService / iOS NEPacketTunnelProvider).
		// Keep tun: completely invariant across tailnet toggles and subscription reloads
		// so mihomo's ReCreateTun sees tunConf.Equal(LastTunConf) == true and never
		// closes the host-owned detached file descriptor.
		mtu := opts.TunMTU
		if mtu <= 0 {
			if runtime.GOOS == "ios" {
				mtu = 4064
			} else {
				mtu = 9000
			}
		}
		setMapScalarTag(tunNode, "enable", "!!bool", "true")
		setMapScalarTag(tunNode, "file-descriptor", "!!int", fmt.Sprintf("%d", opts.TunFD))
		setMapScalar(tunNode, "stack", "gvisor")
		setMapScalarTag(tunNode, "mtu", "!!int", fmt.Sprintf("%d", mtu))
		setMapScalarTag(tunNode, "auto-route", "!!bool", "false")
		setMapScalarTag(tunNode, "auto-detect-interface", "!!bool", "false")
		setMapScalarTag(tunNode, "strict-route", "!!bool", "false")
		setMapScalarTag(tunNode, "recvmsgx", "!!bool", "false")
		setMapScalarTag(tunNode, "sendmsgx", "!!bool", "false")
		setMapScalarTag(tunNode, "processors-per-channel", "!!int", "1")
		setMapSeqStrings(tunNode, "inet4-address", []string{"172.19.0.1/30"})
		setMapSeqStrings(tunNode, "inet6-address", []string{"fdfe:dcba:9876::1/126"})
		setMapSeqStrings(tunNode, "dns-hijack", []string{"any:53", "tcp://any:53"})
		removeMapKeys(tunNode, "route-exclude-address", "inet4-route-exclude-address", "inet6-route-exclude-address")
	} else {
		if opts.EnableTUN {
			setMapScalarTag(tunNode, "enable", "!!bool", "true")
			setMapScalar(tunNode, "stack", "mixed")
			setMapScalarTag(tunNode, "auto-route", "!!bool", "true")
			setMapScalarTag(tunNode, "auto-detect-interface", "!!bool", "true")
			setMapScalarTag(tunNode, "strict-route", "!!bool", "false")
			setMapSeqStrings(tunNode, "dns-hijack", []string{"any:53", "tcp://any:53"})
		} else {
			setMapScalarTag(tunNode, "enable", "!!bool", "false")
		}
		excludeSeq := ensureMapSequence(tunNode, "route-exclude-address")
		ensureSeqStrings(excludeSeq, "127.0.0.0/8", "169.254.0.0/16")
		if embeddedActive {
			removeSeqStrings(excludeSeq, TailscaleCGNATv4, TailscaleCGNATv6)
		} else {
			ensureSeqStrings(excludeSeq, TailscaleCGNATv4, TailscaleCGNATv6)
		}
	}

	// 2. DNS listener (loopback only on desktop; omitted on mobile FD where dns-hijack relays directly)
	// + nameserver-policy["+.ts.net"]
	dnsNode := ensureMapMapping(root, "dns")
	setMapScalarTag(dnsNode, "enable", "!!bool", "true")
	if mobileFD {
		removeMapKeys(dnsNode, "listen")
	} else {
		setMapScalar(dnsNode, "listen", "127.0.0.1:1053")
	}
	policyNode := ensureMapMapping(dnsNode, "nameserver-policy")
	if embeddedActive {
		setMapSeqStrings(policyNode, TailscaleDomainPolicyKey, []string{"ts://" + tsProxyName})
	} else {
		setMapSeqStrings(policyNode, TailscaleDomainPolicyKey, []string{TailscaleMagicDNS})
	}
	if opts.EnableTUN {
		// Merge default Fake-IP blacklist exemptions so Steam, Epic, Windows NCSI,
		// and LAN hosts receive real IPs and survive disconnect without stale 198.18.x.x entries.
		filterModeNode, _ := findMapValue(dnsNode, "fake-ip-filter-mode")
		filterMode := ""
		if filterModeNode != nil {
			filterMode = strings.ToLower(strings.TrimSpace(filterModeNode.Value))
		}
		if filterMode == "" || filterMode == "blacklist" {
			fakeIPSeq := ensureMapSequence(dnsNode, "fake-ip-filter")
			ensureSeqStrings(fakeIPSeq, defaultTunFakeIPFilter...)
		}
		if !mobileFD {
			// Sniffer parses the first packet of every TLS/QUIC/HTTP flow.
			// On mobile the dns-hijack + fake-ip path already knows the
			// domain, so do not inject a sniffer the base config did not ask
			// for; sanitizeMobileConfig tames an inherited one.
			ensureDefaultSniffer(root)
		}
	}

	// 3. Proxies: remove any stale chaka-ts-* entry, inject active embedded node if any
	proxiesSeq := ensureMapSequence(root, "proxies")
	removeProxyByPrefix(proxiesSeq, DefaultTailscaleProxyPrefix)
	if embeddedActive {
		proxiesSeq.Content = append(proxiesSeq.Content, buildTailscaleProxyNode(tsProxyName, opts.ActiveTailnet))
	}

	// 4. Proxy groups: ensure GLOBAL exists and defaults to PROXY (never DIRECT)
	// so mihomo's `mode: global` routes all traffic through the user's selected node.
	ensureGlobalProxyGroup(root)

	// 5. Rules: rewrite Tailscale CIDRs + inject ts.net suffix and custom subnets when embedded
	rulesSeq := ensureMapSequence(root, "rules")
	rewriteRules(rulesSeq, embeddedActive, tsProxyName, opts.ActiveTailnet)
	if disableProcessMatch {
		stripProcessRules(root)
	}

	// 6. In mobile FD handoff mode, drop rule-providers that are never referenced so
	// mihomo does not download and parse multi-MB unused lists under strict Jetsam limits.
	if mobileFD {
		pruneUnusedRuleProviders(root)
	}

	out, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, fmt.Errorf("overlay: marshal yaml: %w", err)
	}
	return out, nil
}

func ensureGlobalProxyGroup(root *yaml.Node) {
	groupsNode, _ := findMapValue(root, "proxy-groups")
	if groupsNode == nil || groupsNode.Kind != yaml.SequenceNode {
		return
	}
	hasProxy := false
	hasGlobal := false
	for _, item := range groupsNode.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		if n, _ := findMapValue(item, "name"); n != nil {
			switch n.Value {
			case "PROXY":
				hasProxy = true
			case "GLOBAL":
				hasGlobal = true
			}
		}
	}
	if !hasProxy || hasGlobal {
		return
	}
	g := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMapScalar(g, "name", "GLOBAL")
	setMapScalar(g, "type", "select")
	setMapSeqStrings(g, "proxies", []string{"PROXY", "DIRECT"})
	groupsNode.Content = append(groupsNode.Content, g)
}

var defaultTunFakeIPFilter = []string{
	"*.lan",
	"*.local",
	"dns.msftncsi.com",
	"www.msftncsi.com",
	"www.msftconnecttest.com",
	"+.msftconnecttest.com",
	"+.msftncsi.com",
	"time.*.com",
	"ntp.*.com",
	"+.stun.*.*",
	"+.stun.*.*.*",
	"captive.apple.com",
	"time.apple.com",
	"time.*.apple.com",
	"swscan.apple.com",
	"mesu.apple.com",
	"+.steampowered.com",
	"+.steamcommunity.com",
	"+.steamcontent.com",
	"+.steamstatic.com",
	"+.steamserver.net",
	"steamcdn-a.akamaihd.net",
	"+.epicgames.com",
	"+.epicgames.dev",
	"+.ol.epicgames.com",
	"+.unrealengine.com",
	"+.battlenet.com.cn",
	"+.blizzard.com",
	"+.xboxlive.com",
	"+.ea.com",
	"+.riotgames.com",
}

func ensureDefaultSniffer(root *yaml.Node) {
	if _, idx := findMapValue(root, "sniffer"); idx >= 0 {
		return
	}
	sniffer := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMapScalarTag(sniffer, "enable", "!!bool", "true")
	setMapScalarTag(sniffer, "force-dns-mapping", "!!bool", "true")
	setMapScalarTag(sniffer, "parse-pure-ip", "!!bool", "true")
	setMapScalarTag(sniffer, "override-destination", "!!bool", "true")

	sniff := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	httpCfg := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMapSeqStrings(httpCfg, "ports", []string{"80", "8080-8880"})
	setMapScalarTag(httpCfg, "override-destination", "!!bool", "true")

	tlsCfg := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMapSeqStrings(tlsCfg, "ports", []string{"443", "8443"})

	quicCfg := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMapSeqStrings(quicCfg, "ports", []string{"443", "8443"})

	sniff.Content = append(sniff.Content,
		scalarNode("HTTP"), httpCfg,
		scalarNode("TLS"), tlsCfg,
		scalarNode("QUIC"), quicCfg,
	)
	sniffer.Content = append(sniffer.Content, scalarNode("sniff"), sniff)
	root.Content = append(root.Content, scalarNode("sniffer"), sniffer)
}

func buildTailscaleProxyNode(name string, ts *EmbeddedTailnet) *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setMapScalar(m, "name", name)
	setMapScalar(m, "type", "tailscale")
	if ts.Hostname != "" {
		setMapScalar(m, "hostname", ts.Hostname)
	}
	if ts.AuthKey != "" {
		setMapScalar(m, "auth-key", ts.AuthKey)
	}
	if ts.ControlURL != "" {
		setMapScalar(m, "control-url", ts.ControlURL)
	}
	if ts.StateDir != "" {
		setMapScalar(m, "state-dir", ts.StateDir)
	}
	setMapScalarTag(m, "ephemeral", "!!bool", boolStr(ts.Ephemeral))
	setMapScalarTag(m, "udp", "!!bool", "true")
	setMapScalarTag(m, "accept-routes", "!!bool", boolStr(ts.AcceptRoutes))
	if ts.ExitNode != "" {
		setMapScalar(m, "exit-node", ts.ExitNode)
		setMapScalarTag(m, "exit-node-allow-lan-access", "!!bool", boolStr(ts.ExitNodeAllowLanAccess))
	}
	return m
}

func rewriteRules(rulesSeq *yaml.Node, embeddedActive bool, tsProxyName string, ts *EmbeddedTailnet) {
	kept := make([]*yaml.Node, 0, len(rulesSeq.Content)+4)
	matchIdx := -1

	for _, item := range rulesSeq.Content {
		if item.Kind != yaml.ScalarNode {
			kept = append(kept, item)
			continue
		}
		rule := strings.TrimSpace(item.Value)

		// Drop previously injected Chaka tailscale suffix rules before re-emitting.
		if strings.HasPrefix(rule, "DOMAIN-SUFFIX,ts.net,"+DefaultTailscaleProxyPrefix) {
			continue
		}
		if strings.HasPrefix(rule, "IP-CIDR,") && strings.Contains(rule, ","+DefaultTailscaleProxyPrefix) {
			// Normalize base CGNAT rule back or update in place below.
			if strings.HasPrefix(rule, "IP-CIDR,"+TailscaleCGNATv4+",") {
				item = scalarNode(cgnatRule("IP-CIDR", TailscaleCGNATv4, embeddedActive, tsProxyName))
			} else {
				continue
			}
		} else if strings.HasPrefix(rule, "IP-CIDR6,") && strings.Contains(rule, ","+DefaultTailscaleProxyPrefix) {
			if strings.HasPrefix(rule, "IP-CIDR6,"+TailscaleCGNATv6+",") {
				item = scalarNode(cgnatRule("IP-CIDR6", TailscaleCGNATv6, embeddedActive, tsProxyName))
			} else {
				continue
			}
		} else if strings.HasPrefix(rule, "IP-CIDR,"+TailscaleCGNATv4+",") {
			item = scalarNode(cgnatRule("IP-CIDR", TailscaleCGNATv4, embeddedActive, tsProxyName))
		} else if strings.HasPrefix(rule, "IP-CIDR6,"+TailscaleCGNATv6+",") {
			item = scalarNode(cgnatRule("IP-CIDR6", TailscaleCGNATv6, embeddedActive, tsProxyName))
		}

		if strings.HasPrefix(rule, "MATCH,") && matchIdx == -1 {
			matchIdx = len(kept)
		}
		kept = append(kept, item)
	}

	if embeddedActive && ts != nil {
		inject := make([]*yaml.Node, 0, 1+len(ts.SubnetRoutes))
		inject = append(inject, scalarNode("DOMAIN-SUFFIX,ts.net,"+tsProxyName))
		for _, cidr := range ts.SubnetRoutes {
			c := strings.TrimSpace(cidr)
			if c == "" {
				continue
			}
			kind := "IP-CIDR"
			if strings.Contains(c, ":") {
				kind = "IP-CIDR6"
			}
			inject = append(inject, scalarNode(fmt.Sprintf("%s,%s,%s,no-resolve", kind, c, tsProxyName)))
		}
		// Insert right before MATCH so non-Tailscale rules keep exact priority.
		if matchIdx >= 0 {
			out := make([]*yaml.Node, 0, len(kept)+len(inject))
			out = append(out, kept[:matchIdx]...)
			out = append(out, inject...)
			out = append(out, kept[matchIdx:]...)
			kept = out
		} else {
			kept = append(kept, inject...)
		}
	}

	rulesSeq.Content = kept
}

func cgnatRule(kind, cidr string, embeddedActive bool, tsProxyName string) string {
	target := "DIRECT"
	if embeddedActive && tsProxyName != "" {
		target = tsProxyName
	}
	return fmt.Sprintf("%s,%s,%s,no-resolve", kind, cidr, target)
}

func boolStr(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func scalarNode(val string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val}
}

func findMapValue(m *yaml.Node, key string) (*yaml.Node, int) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1], i + 1
		}
	}
	return nil, -1
}

func setMapScalar(m *yaml.Node, key, val string) {
	setMapScalarTag(m, key, "!!str", val)
}

func setMapScalarTag(m *yaml.Node, key, tag, val string) {
	if existing, _ := findMapValue(m, key); existing != nil {
		existing.Kind = yaml.ScalarNode
		existing.Tag = tag
		existing.Value = val
		existing.Style = 0
		return
	}
	m.Content = append(m.Content,
		scalarNode(key),
		&yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: val},
	)
}

func removeMapKeys(m *yaml.Node, keys ...string) {
	drop := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		drop[k] = struct{}{}
	}
	kept := make([]*yaml.Node, 0, len(m.Content))
	for i := 0; i+1 < len(m.Content); i += 2 {
		if _, ok := drop[m.Content[i].Value]; ok {
			continue
		}
		kept = append(kept, m.Content[i], m.Content[i+1])
	}
	m.Content = kept
}

func ensureMapMapping(m *yaml.Node, key string) *yaml.Node {
	if existing, _ := findMapValue(m, key); existing != nil && existing.Kind == yaml.MappingNode {
		return existing
	}
	sub := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if _, idx := findMapValue(m, key); idx >= 0 {
		m.Content[idx] = sub
		return sub
	}
	m.Content = append(m.Content, scalarNode(key), sub)
	return sub
}

func ensureMapSequence(m *yaml.Node, key string) *yaml.Node {
	if existing, _ := findMapValue(m, key); existing != nil && existing.Kind == yaml.SequenceNode {
		return existing
	}
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	if _, idx := findMapValue(m, key); idx >= 0 {
		m.Content[idx] = seq
		return seq
	}
	m.Content = append(m.Content, scalarNode(key), seq)
	return seq
}

func setMapSeqStrings(m *yaml.Node, key string, vals []string) {
	seq := ensureMapSequence(m, key)
	seq.Content = make([]*yaml.Node, 0, len(vals))
	for _, v := range vals {
		seq.Content = append(seq.Content, scalarNode(v))
	}
}

func removeSeqStrings(seq *yaml.Node, targets ...string) {
	drop := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		drop[t] = struct{}{}
	}
	kept := make([]*yaml.Node, 0, len(seq.Content))
	for _, item := range seq.Content {
		if item.Kind == yaml.ScalarNode {
			if _, ok := drop[strings.TrimSpace(item.Value)]; ok {
				continue
			}
		}
		kept = append(kept, item)
	}
	seq.Content = kept
}

func ensureSeqStrings(seq *yaml.Node, vals ...string) {
	have := make(map[string]struct{}, len(seq.Content))
	for _, item := range seq.Content {
		if item.Kind == yaml.ScalarNode {
			have[strings.TrimSpace(item.Value)] = struct{}{}
		}
	}
	for _, v := range vals {
		if _, ok := have[v]; !ok {
			seq.Content = append(seq.Content, scalarNode(v))
		}
	}
}

func removeProxyByPrefix(seq *yaml.Node, prefix string) {
	kept := make([]*yaml.Node, 0, len(seq.Content))
	for _, item := range seq.Content {
		if item.Kind == yaml.MappingNode {
			if n, _ := findMapValue(item, "name"); n != nil && strings.HasPrefix(n.Value, prefix) {
				continue
			}
		}
		kept = append(kept, item)
	}
	seq.Content = kept
}

// sanitizeMobileConfig tames subscription-inherited background work that is
// harmless on desktop but fatal inside a 50 MiB iOS packet-tunnel extension:
// eager url-test health checks over every node, hourly provider/rule-set
// re-downloads + re-parses, geo auto-update, bbolt profile persistence, and
// pure-IP sniffing. Routing semantics (rules, groups, selected node) are
// untouched; only cadence and persistence change.
func sanitizeMobileConfig(root *yaml.Node) {
	// No concurrent dial racing (doubles sockets/CPU per connection).
	setMapScalarTag(root, "tcp-concurrent", "!!bool", "false")
	// Never auto-download geo databases inside the extension; use the
	// memory-conservative loader for whatever is already on disk.
	setMapScalarTag(root, "geo-auto-update", "!!bool", "false")
	setMapScalar(root, "geodata-loader", "memconservative")

	// Disable inherited NTP sync and unused desktop inbound servers inside mobile extensions.
	removeMapKeys(root,
		"redir-port",
		"tproxy-port",
		"ss-config",
		"vmess-config",
		"tuic-server",
	)
	if ntpNode, _ := findMapValue(root, "ntp"); ntpNode != nil && ntpNode.Kind == yaml.MappingNode {
		setMapScalarTag(ntpNode, "enable", "!!bool", "false")
	}

	// bbolt cache.db writes + fake-ip persistence cost IO and RAM; the host
	// app owns selected-node persistence.
	profile := ensureMapMapping(root, "profile")
	setMapScalarTag(profile, "store-selected", "!!bool", "false")
	setMapScalarTag(profile, "store-fake-ip", "!!bool", "false")

	// Health-check groups: lazy (only when the group is actually used) and
	// at most every 15 minutes. Subscription defaults are commonly
	// interval: 300, lazy: false across many groups, i.e. a permanent
	// all-node probe storm starting the moment the tunnel connects.
	// Also strip interval on select groups: mihomo still starts an automatic
	// health-check ticker if a select group inherits an explicit interval > 0.
	if groups, _ := findMapValue(root, "proxy-groups"); groups != nil && groups.Kind == yaml.SequenceNode {
		for _, item := range groups.Content {
			if item.Kind != yaml.MappingNode {
				continue
			}
			typ, _ := findMapValue(item, "type")
			if typ == nil {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(typ.Value)) {
			case "url-test", "fallback", "load-balance":
				setMapScalarTag(item, "lazy", "!!bool", "true")
				ensureMinInterval(item, "interval", 900)
			case "select":
				removeMapKeys(item, "interval")
			}
			if hc, _ := findMapValue(item, "health-check"); hc != nil && hc.Kind == yaml.MappingNode {
				setMapScalarTag(hc, "lazy", "!!bool", "true")
				ensureMinInterval(hc, "interval", 900)
			}
		}
	}

	// Proxy providers: re-fetch at most daily; health checks lazy/15m.
	if providers, _ := findMapValue(root, "proxy-providers"); providers != nil && providers.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(providers.Content); i += 2 {
			p := providers.Content[i+1]
			if p.Kind != yaml.MappingNode {
				continue
			}
			ensureMinInterval(p, "interval", 86400)
			if hc, _ := findMapValue(p, "health-check"); hc != nil && hc.Kind == yaml.MappingNode {
				setMapScalarTag(hc, "lazy", "!!bool", "true")
				ensureMinInterval(hc, "interval", 900)
			}
		}
	}

	// Rule providers: re-download + re-parse at most daily inside the
	// extension (host-side prefetch keeps files fresh).
	if providers, _ := findMapValue(root, "rule-providers"); providers != nil && providers.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(providers.Content); i += 2 {
			p := providers.Content[i+1]
			if p.Kind != yaml.MappingNode {
				continue
			}
			ensureMinInterval(p, "interval", 86400)
		}
	}

	// Inherited sniffer: keep domain sniffing, drop pure-IP parsing (the
	// expensive path) since fake-ip mapping already covers hijacked DNS.
	if sniffer, _ := findMapValue(root, "sniffer"); sniffer != nil && sniffer.Kind == yaml.MappingNode {
		setMapScalarTag(sniffer, "parse-pure-ip", "!!bool", "false")
		setMapScalarTag(sniffer, "force-dns-mapping", "!!bool", "false")
	}
}

// ensureMinInterval raises an integer seconds field to at least min,
// inserting it when absent or unparseable.
func ensureMinInterval(m *yaml.Node, key string, min int) {
	if existing, _ := findMapValue(m, key); existing != nil {
		if v, err := strconv.Atoi(strings.TrimSpace(existing.Value)); err == nil && v >= min {
			return
		}
	}
	setMapScalarTag(m, key, "!!int", strconv.Itoa(min))
}

func pruneUnusedRuleProviders(root *yaml.Node) {
	rpNode, _ := findMapValue(root, "rule-providers")
	if rpNode == nil || rpNode.Kind != yaml.MappingNode || len(rpNode.Content) == 0 {
		return
	}
	used := make(map[string]struct{})

	// 1. Scan rules and sub-rules for RULE-SET,<name> (including compound rules).
	if rulesNode, _ := findMapValue(root, "rules"); rulesNode != nil && rulesNode.Kind == yaml.SequenceNode {
		collectRuleSetRefsFromSeq(rulesNode, used)
	}
	if subRulesNode, _ := findMapValue(root, "sub-rules"); subRulesNode != nil && subRulesNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(subRulesNode.Content); i += 2 {
			if seq := subRulesNode.Content[i+1]; seq != nil && seq.Kind == yaml.SequenceNode {
				collectRuleSetRefsFromSeq(seq, used)
			}
		}
	}

	// 2. Scan tun route-address-set and route-exclude-address-set.
	if tunNode, _ := findMapValue(root, "tun"); tunNode != nil && tunNode.Kind == yaml.MappingNode {
		for _, key := range []string{"route-address-set", "route-exclude-address-set"} {
			if seq, _ := findMapValue(tunNode, key); seq != nil && seq.Kind == yaml.SequenceNode {
				for _, item := range seq.Content {
					if item.Kind == yaml.ScalarNode {
						if name := strings.TrimSpace(item.Value); name != "" {
							used[name] = struct{}{}
						}
					}
				}
			}
		}
	}

	// 3. Scan dns nameserver-policy keys and fake-ip-filter items for rule-set:<name>.
	if dnsNode, _ := findMapValue(root, "dns"); dnsNode != nil && dnsNode.Kind == yaml.MappingNode {
		if policyNode, _ := findMapValue(dnsNode, "nameserver-policy"); policyNode != nil && policyNode.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(policyNode.Content); i += 2 {
				collectPrefixedRuleSetRefs(policyNode.Content[i].Value, used)
			}
		}
		if filterNode, _ := findMapValue(dnsNode, "fake-ip-filter"); filterNode != nil && filterNode.Kind == yaml.SequenceNode {
			for _, item := range filterNode.Content {
				if item.Kind == yaml.ScalarNode {
					collectPrefixedRuleSetRefs(item.Value, used)
				}
			}
		}
	}

	// 4. Scan sniffer skip-domain / force-domain for rule-set:<name>.
	if snifferNode, _ := findMapValue(root, "sniffer"); snifferNode != nil && snifferNode.Kind == yaml.MappingNode {
		for _, key := range []string{"skip-domain", "force-domain"} {
			if seq, _ := findMapValue(snifferNode, key); seq != nil && seq.Kind == yaml.SequenceNode {
				for _, item := range seq.Content {
					if item.Kind == yaml.ScalarNode {
						collectPrefixedRuleSetRefs(item.Value, used)
					}
				}
			}
		}
	}

	kept := make([]*yaml.Node, 0, len(rpNode.Content))
	for i := 0; i+1 < len(rpNode.Content); i += 2 {
		name := strings.TrimSpace(rpNode.Content[i].Value)
		if _, ok := used[name]; ok {
			kept = append(kept, rpNode.Content[i], rpNode.Content[i+1])
		}
	}
	rpNode.Content = kept
}

func collectRuleSetRefsFromSeq(seq *yaml.Node, used map[string]struct{}) {
	const needle = "RULE-SET,"
	for _, item := range seq.Content {
		if item.Kind != yaml.ScalarNode {
			continue
		}
		raw := item.Value
		upper := strings.ToUpper(raw)
		offset := 0
		for {
			idx := strings.Index(upper[offset:], needle)
			if idx < 0 {
				break
			}
			start := offset + idx + len(needle)
			end := start
			for end < len(raw) && raw[end] != ',' && raw[end] != ')' {
				end++
			}
			if name := strings.TrimSpace(raw[start:end]); name != "" {
				used[name] = struct{}{}
			}
			offset = end
		}
	}
}

func collectPrefixedRuleSetRefs(raw string, used map[string]struct{}) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) <= len("rule-set:") {
		return
	}
	if !strings.EqualFold(trimmed[:len("rule-set:")], "rule-set:") {
		return
	}
	for _, part := range strings.Split(trimmed[len("rule-set:"):], ",") {
		if name := strings.TrimSpace(part); name != "" {
			used[name] = struct{}{}
		}
	}
}

var processRulePrefixes = []string{
	"PROCESS-NAME,",
	"PROCESS-PATH,",
	"PROCESS-NAME-REGEX,",
	"PROCESS-PATH-REGEX,",
	"PROCESS-NAME-WILDCARD,",
	"PROCESS-PATH-WILDCARD,",
	"UID,",
}

func stripProcessRules(root *yaml.Node) {
	if rulesNode, _ := findMapValue(root, "rules"); rulesNode != nil && rulesNode.Kind == yaml.SequenceNode {
		stripProcessRulesFromSeq(rulesNode)
	}
	if subRulesNode, _ := findMapValue(root, "sub-rules"); subRulesNode != nil && subRulesNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(subRulesNode.Content); i += 2 {
			if seq := subRulesNode.Content[i+1]; seq != nil && seq.Kind == yaml.SequenceNode {
				stripProcessRulesFromSeq(seq)
			}
		}
	}
}

func stripProcessRulesFromSeq(seq *yaml.Node) {
	kept := make([]*yaml.Node, 0, len(seq.Content))
	for _, item := range seq.Content {
		if item.Kind == yaml.ScalarNode {
			upper := strings.ToUpper(strings.TrimSpace(item.Value))
			drop := false
			for _, prefix := range processRulePrefixes {
				if strings.HasPrefix(upper, prefix) {
					drop = true
					break
				}
			}
			if drop {
				continue
			}
		}
		kept = append(kept, item)
	}
	seq.Content = kept
}
