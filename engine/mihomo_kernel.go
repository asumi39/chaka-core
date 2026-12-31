//go:build with_gvisor

package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asumi39/chaka-core/kernelrpc"
	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/adapter/outboundgroup"
	"github.com/metacubex/mihomo/component/resolver"
	"github.com/metacubex/mihomo/config"
	"github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/dns"
	"github.com/metacubex/mihomo/hub"
	"github.com/metacubex/mihomo/hub/executor"
	"github.com/metacubex/mihomo/hub/route"
	"github.com/metacubex/mihomo/listener"
	LC "github.com/metacubex/mihomo/listener/config"
	"github.com/metacubex/mihomo/listener/sing_tun"
	mlog "github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/tunnel"
	"github.com/metacubex/mihomo/tunnel/statistic"
)

// MihomoVersion identifies the pinned embedded MetaCubeX/mihomo core.
const MihomoVersion = "v1.19.36"

var tunCheckSeq atomic.Uint64

// MihomoKernel embeds MetaCubeX/mihomo directly with gVisor TUN and native
// type: tailscale + ts:// MagicDNS support (requires build tag `with_gvisor`).
type MihomoKernel struct {
	mu         sync.Mutex
	homeDir    string
	running    bool
	mobileMode bool
}

// NewMihomoKernel sets mihomo's isolated home directory and returns a live Kernel.
func NewMihomoKernel(homeDir string) (*MihomoKernel, error) {
	if homeDir != "" {
		if err := os.MkdirAll(homeDir, 0o700); err != nil {
			return nil, fmt.Errorf("mihomo: mkdir homeDir: %w", err)
		}
		constant.SetHomeDir(homeDir)
	}
	return &MihomoKernel{homeDir: homeDir}, nil
}

// SetHomeDir updates mihomo's home directory so static privileged helpers can
// serve the active desktop user's isolated state and tailnets directory.
func (m *MihomoKernel) SetHomeDir(dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dir == "" || dir == m.homeDir {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mihomo: mkdir homeDir: %w", err)
	}
	constant.SetHomeDir(dir)
	m.homeDir = dir
	return nil
}

// SetMobileMode marks this kernel as running inside a mobile VPN extension
// (Android VpnService / iOS NEPacketTunnelProvider) where FD-backed TUN does not
// require root privileges and OS DNS flushing is handled by the host platform.
func (m *MihomoKernel) SetMobileMode(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mobileMode = enabled
}

func (m *MihomoKernel) Mode() string { return "mihomo/" + MihomoVersion }
func (m *MihomoKernel) Privileged() bool {
	m.mu.Lock()
	mob := m.mobileMode
	m.mu.Unlock()
	return mob || kernelrpc.IsPrivileged()
}

// Validate parses and validates cfgYAML without modifying the running kernel.
func (m *MihomoKernel) Validate(cfgYAML []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mihomo: panic during config validation: %v", r)
		}
	}()
	_, err = executor.ParseWithBytes(cfgYAML)
	if err != nil {
		return fmt.Errorf("mihomo: invalid config: %w", err)
	}
	return nil
}

func (m *MihomoKernel) Start(cfgYAML []byte) (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mihomo: panic during start: %v", r)
		}
	}()
	cfg, err := executor.ParseWithBytes(cfgYAML)
	if err != nil {
		return fmt.Errorf("mihomo: parse config: %w", err)
	}
	if err := m.applyConfigChecked(cfg, true); err != nil {
		releaseListeners()
		executor.Shutdown()
		return err
	}
	if m.mobileMode {
		runtime.GC()
		debug.FreeOSMemory()
	}
	m.running = true
	return nil
}

func (m *MihomoKernel) Reload(cfgYAML []byte) (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mihomo: panic during reload: %v", r)
		}
	}()
	cfg, err := executor.ParseWithBytes(cfgYAML)
	if err != nil {
		return fmt.Errorf("mihomo: parse reload config: %w", err)
	}
	if err := m.applyConfigChecked(cfg, false); err != nil {
		return err
	}
	if m.mobileMode {
		runtime.GC()
		debug.FreeOSMemory()
	}
	return nil
}

// applyConfigChecked runs hub.ApplyConfig and detects silent TUN startup failures
// caused by mihomo v1.19.36 shadowing `err` inside listener.ReCreateTun.
func (m *MihomoKernel) applyConfigChecked(cfg *config.Config, isStart bool) error {
	if isStart {
		listener.ReCreateTun(LC.Tun{Enable: false}, tunnel.Tunnel)
	}
	expectTunStart := false
	if cfg.General.Tun.Enable {
		if isStart {
			expectTunStart = true
		} else {
			prev := listener.GetTunConf()
			prev.Sort()
			next := cfg.General.Tun
			next.Sort()
			expectTunStart = !next.Equal(prev)
		}
	}
	if !expectTunStart {
		hub.ApplyConfig(cfg)
		return nil
	}

	sub := mlog.Subscribe()
	sentinel := fmt.Sprintf("chaka:tun-check:%d", tunCheckSeq.Add(1))
	sentinelDone := make(chan struct{})
	var (
		wg              sync.WaitGroup
		logMu           sync.Mutex
		sawTunListening bool
		lastTunErr      string
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		var once sync.Once
		for ev := range sub {
			if ev.Payload == sentinel {
				once.Do(func() { close(sentinelDone) })
				continue
			}
			if strings.Contains(ev.Payload, "[TUN] Tun adapter listening at:") {
				logMu.Lock()
				sawTunListening = true
				logMu.Unlock()
			} else if ev.LogLevel == mlog.ERROR && strings.Contains(ev.Payload, "TUN") {
				logMu.Lock()
				lastTunErr = ev.Payload
				logMu.Unlock()
			}
		}
		once.Do(func() { close(sentinelDone) })
	}()

	hub.ApplyConfig(cfg)
	mlog.Debugln("%s", sentinel)

	timer := time.NewTimer(200 * time.Millisecond)
	select {
	case <-sentinelDone:
	case <-timer.C:
	}
	timer.Stop()
	mlog.UnSubscribe(sub)
	wg.Wait()

	logMu.Lock()
	ok := sawTunListening
	detail := lastTunErr
	logMu.Unlock()

	if !ok {
		listener.ReCreateTun(LC.Tun{Enable: false}, tunnel.Tunnel)
		if detail == "" {
			probe, probeErr := sing_tun.New(cfg.General.Tun, tunnel.Tunnel)
			if probeErr != nil {
				detail = probeErr.Error()
			} else if probe != nil {
				_ = probe.Close()
				detail = "TUN listener did not start during ApplyConfig"
			} else {
				detail = "unknown TUN error"
			}
		}
		return fmt.Errorf("mihomo: TUN listener failed to start: %s", detail)
	}
	return nil
}

func (m *MihomoKernel) Stop() (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mihomo: panic during stop: %v", r)
		}
	}()
	_ = m.closeAllLocked()
	releaseListeners()
	executor.Shutdown()
	if !m.mobileMode {
		kernelrpc.FlushSystemDNSCache()
	}
	m.running = false
	return nil
}

// SetModeFast switches tunnel mode in-place and closes active connections,
// avoiding a full TUN/tsnet teardown on Smart <-> Global toggles.
func (m *MihomoKernel) SetModeFast(mode string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return nil
	}
	switch mode {
	case "rule":
		tunnel.SetMode(tunnel.Rule)
	case "global":
		tunnel.SetMode(tunnel.Global)
	default:
		return fmt.Errorf("mihomo: unsupported mode %q", mode)
	}
	_ = m.closeAllLocked()
	return nil
}

// CloseAllConnections terminates all tracked active proxy connections.
func (m *MihomoKernel) CloseAllConnections() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closeAllLocked()
}

func (m *MihomoKernel) closeAllLocked() int {
	mgr := statistic.DefaultManager
	if mgr == nil {
		return 0
	}
	var toClose []statistic.Tracker
	mgr.Range(func(c statistic.Tracker) bool {
		toClose = append(toClose, c)
		return true
	})
	for _, c := range toClose {
		_ = c.Close()
	}
	return len(toClose)
}

// FlushDNS clears mihomo's DNS response cache while preserving active Fake-IP
// mappings so browsers and apps holding 198.18.x.x addresses are not dropped.
func (m *MihomoKernel) FlushDNS() {
	defer func() { _ = recover() }()
	resolver.ClearCache()
}

func (m *MihomoKernel) SelectProxy(group, name string) error {
	proxies := tunnel.Proxies()
	raw, ok := proxies[group]
	if !ok {
		return fmt.Errorf("mihomo: proxy group %q not found", group)
	}
	p, ok := raw.(*adapter.Proxy)
	if !ok {
		return fmt.Errorf("mihomo: proxy group %q has unexpected type %T", group, raw)
	}
	sel, ok := p.ProxyAdapter.(*outboundgroup.Selector)
	if !ok {
		return fmt.Errorf("mihomo: proxy group %q is not a Selector (%T)", group, p.ProxyAdapter)
	}
	return sel.Set(name)
}

func (m *MihomoKernel) Delay(name, url string) (int, error) {
	proxies := tunnel.Proxies()
	raw, ok := proxies[name]
	if !ok {
		return 0, fmt.Errorf("mihomo: proxy %q not found", name)
	}
	p, ok := raw.(*adapter.Proxy)
	if !ok {
		return 0, fmt.Errorf("mihomo: proxy %q has unexpected type %T", name, raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	delay, err := p.URLTest(ctx, url, nil)
	if err != nil {
		return 0, err
	}
	return int(delay), nil
}

// releaseListeners closes the listeners executor.Shutdown() leaves bound
// (external-controller, DNS, HTTP/SOCKS/mixed, TUN) without touching mihomo's
// global log level (which races with in-flight proxy goroutines).
func releaseListeners() {
	defer func() { _ = recover() }()
	route.ReCreateServer(&route.Config{})
	dns.ReCreateServer("", nil, nil)
	listener.ReCreateHTTP(0, tunnel.Tunnel)
	listener.ReCreateSocks(0, tunnel.Tunnel)
	listener.ReCreateMixed(0, tunnel.Tunnel)
	listener.ReCreateTun(LC.Tun{Enable: false}, tunnel.Tunnel)
}

// TrafficStats returns cumulative proxied bytes and live connection count
// from mihomo's statistic manager, for host heat/loop diagnostics. A packet
// loop shows up as bytes/connections climbing fast while the user is idle.
func TrafficStats() (uploadBytes, downloadBytes, connections int64) {
	mgr := statistic.DefaultManager
	if mgr == nil {
		return 0, 0, 0
	}
	uploadBytes = mgr.UploadTotal()
	downloadBytes = mgr.DownloadTotal()
	mgr.Range(func(c statistic.Tracker) bool {
		connections++
		return true
	})
	return uploadBytes, downloadBytes, connections
}
