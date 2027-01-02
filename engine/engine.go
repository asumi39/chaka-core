// Package engine orchestrates subscription management, overlay compilation,
// mutually exclusive Tailnet switching, and the embedded mihomo kernel.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/asumi39/chaka-core/diaglog"
	"github.com/asumi39/chaka-core/kernelrpc"
	"github.com/asumi39/chaka-core/overlay"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
	"github.com/asumi39/chaka-core/sub"
	"github.com/asumi39/chaka-core/sysproxy"
	"github.com/asumi39/chaka-core/tailscale"
	"github.com/asumi39/chaka-core/updater"
)

const (
	CoreVersion      = "0.2.0"
	globalProxyGroup = "GLOBAL"
)

// Kernel abstracts the embedded mihomo core (v1.19.36+).
type Kernel interface {
	Mode() string
	Privileged() bool
	Validate(cfgYAML []byte) error
	Start(cfgYAML []byte) error
	Reload(cfgYAML []byte) error
	Stop() error
	SetModeFast(mode string) error
	SelectProxy(group, name string) error
	CloseAllConnections() int
	FlushDNS()
	Delay(name, url string) (int, error)
}

type staleRemoteStopper interface {
	StopStaleRemote()
}

// StubKernel is an in-memory Kernel implementation for scaffolding and tests.
type StubKernel struct {
	mu           sync.Mutex
	running      bool
	lastYAML     []byte
	selected     map[string]string
	lastMode     string
	validateErr  error
	reloadErr    error
	closedCount  int
	flushedCount int
	startCount   int
	reloadCount  int
}

func NewStubKernel() *StubKernel {
	return &StubKernel{selected: map[string]string{}}
}

func (s *StubKernel) Mode() string     { return "stub" }
func (s *StubKernel) Privileged() bool { return true }

func (s *StubKernel) Validate(cfgYAML []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.validateErr != nil {
		return s.validateErr
	}
	if len(cfgYAML) == 0 {
		return fmt.Errorf("empty config")
	}
	return nil
}

func (s *StubKernel) Start(cfgYAML []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = true
	s.startCount++
	s.lastYAML = append([]byte(nil), cfgYAML...)
	return nil
}

func (s *StubKernel) Reload(cfgYAML []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return nil
	}
	if s.reloadErr != nil {
		return s.reloadErr
	}
	s.reloadCount++
	s.lastYAML = append([]byte(nil), cfgYAML...)
	return nil
}

func (s *StubKernel) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	return nil
}

func (s *StubKernel) SetModeFast(mode string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastMode = mode
	s.closedCount++
	return nil
}

func (s *StubKernel) SelectProxy(group, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.selected[group] = name
	return nil
}

func (s *StubKernel) CloseAllConnections() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closedCount++
	return 0
}

func (s *StubKernel) FlushDNS() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.flushedCount++
}

func (s *StubKernel) Delay(name, url string) (int, error) {
	return 0, fmt.Errorf("delay test requires live mihomo kernel")
}

// LastYAML returns a copy of the most recently compiled runtime YAML (useful for diagnostics/tests).
func (s *StubKernel) LastYAML() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.lastYAML...)
}

// ReloadCount returns the number of Reload calls recorded on the stub kernel.
func (s *StubKernel) ReloadCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reloadCount
}

type persistedAccount struct {
	BaseURL            string                 `json:"baseUrl,omitempty"`
	FallbackBases      []string               `json:"fallbackBases,omitempty"`
	Service            string                 `json:"service,omitempty"`
	ConfigURL          string                 `json:"configUrl,omitempty"`
	DiagPingURL        string                 `json:"diagPingUrl,omitempty"`
	DelayTestURL       string                 `json:"delayTestUrl,omitempty"`
	PortalURL          string                 `json:"portalUrl,omitempty"`
	Token              string                 `json:"token,omitempty"`
	Code               string                 `json:"code,omitempty"`
	ExpiresAt          string                 `json:"expiresAt,omitempty"`
	Title              string                 `json:"title,omitempty"`
	ConfigETag         string                 `json:"configEtag,omitempty"`
	UpdateIntervalSecs int                    `json:"updateIntervalSecs,omitempty"`
	LastRefreshUnix    int64                  `json:"lastRefreshUnix,omitempty"`
	Quota              v1.Quota               `json:"quota"`
	DailyTraffic       []v1.DailyTrafficPoint `json:"dailyTraffic,omitempty"`
	Groups             []v1.NodeGroup         `json:"groups,omitempty"`
	ClientUpdate       sub.ClientUpdateMeta   `json:"clientUpdate,omitempty"`
	Announcement       *v1.AnnouncementInfo   `json:"announcement,omitempty"`
}

// Controller is the single state machine driving desktop IPC and mobile FFI.
type Controller struct {
	sysProxyMu     sync.Mutex // lock order: always acquire sysProxyMu before mu
	mu             sync.Mutex
	dataDir        string
	ownerUID       int
	subClient      *sub.Client
	updateClient   *updater.Client
	tsMgr          *tailscale.Manager
	kernel         Kernel
	sysProxy       sysproxy.Manager
	mixedPort      int
	controllerAddr string

	connected    bool
	mobileMode   bool
	tunFD        int
	mode         v1.ProxyMode
	tunnelMode   v1.TunnelMode
	selectedNode string
	account      persistedAccount
	updateCfg    persistedUpdateConfig
	baseYAML     []byte
	groups       []v1.NodeGroup
	lastError    string
	listeners    []func(v1.StateSnapshot)

	logStore      *diaglog.Store
	startedAt     time.Time
	stopLogBridge func()
	remoteLogMu   sync.Mutex
	remoteLogSeq  uint64
}

// Options configures a new Controller instance.
type Options struct {
	DataDir        string
	OwnerUID       int // non-root UID owning files under DataDir when running as root
	Kernel         Kernel
	SysProxy       sysproxy.Manager
	MixedPort      int
	SubClient      *sub.Client
	UpdateClient   *updater.Client
	SystemTS       *tailscale.SystemDriver
	ControllerAddr string
	MobileMode     bool
	LogStore       *diaglog.Store
}

// NewController initializes atomic storage, performs crash recovery cleanup for
// dirty OS system proxies, and wires the Tailscale manager and kernel adapter.
func NewController(opts Options) (*Controller, error) {
	if opts.DataDir != "" {
		if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
			return nil, fmt.Errorf("engine: mkdir dataDir: %w", err)
		}
		chownTreeIfRoot(opts.DataDir, opts.OwnerUID)
	}
	if opts.Kernel == nil {
		opts.Kernel = NewStubKernel()
	}
	if opts.DataDir != "" {
		if setter, ok := opts.Kernel.(interface{ SetDataDir(string) }); ok {
			setter.SetDataDir(opts.DataDir)
		}
	}
	if opts.SysProxy == nil {
		opts.SysProxy = sysproxy.NoopManager{}
	}
	if opts.MixedPort <= 0 {
		opts.MixedPort = sysproxy.DefaultMixedPort
	}
	if opts.SubClient == nil {
		opts.SubClient = sub.NewClient()
	}
	if opts.UpdateClient == nil {
		opts.UpdateClient = updater.NewClient()
	}
	tsMgr, err := tailscale.NewManager(opts.DataDir, opts.SystemTS)
	if err != nil {
		return nil, err
	}
	tsMgr.SetOwnerUID(opts.OwnerUID)
	initialTunnel := v1.TunnelSystemProxy
	if opts.MobileMode {
		initialTunnel = v1.TunnelTUN
	}
	logStore := opts.LogStore
	if logStore == nil {
		if opts.MobileMode {
			logStore = diaglog.NewStore(diaglog.DefaultMobileCapacity, diaglog.LevelWarn)
		} else {
			logStore = diaglog.NewStore(diaglog.DefaultDesktopCapacity, diaglog.LevelInfo)
		}
	}
	var stopBridge func()
	if _, isStub := opts.Kernel.(*StubKernel); !isStub {
		stopBridge = StartMihomoLogBridge(logStore)
	}
	c := &Controller{
		dataDir:        opts.DataDir,
		ownerUID:       opts.OwnerUID,
		subClient:      opts.SubClient,
		updateClient:   opts.UpdateClient,
		tsMgr:          tsMgr,
		kernel:         opts.Kernel,
		sysProxy:       opts.SysProxy,
		mixedPort:      opts.MixedPort,
		controllerAddr: opts.ControllerAddr,
		mobileMode:     opts.MobileMode,
		mode:           v1.ModeRule,
		tunnelMode:     initialTunnel,
		logStore:       logStore,
		startedAt:      time.Now(),
		stopLogBridge:  stopBridge,
	}
	c.loadPersisted()
	c.logf(diaglog.LevelInfo, "core", "controller initialized (core=%s, mobile=%v, kernel=%s)", CoreVersion, c.mobileMode, c.kernel.Mode())
	return c, nil
}

func (c *Controller) accountPath() string        { return filepath.Join(c.dataDir, "account.json") }
func (c *Controller) baseYAMLPath() string       { return filepath.Join(c.dataDir, "base.yaml") }
func (c *Controller) baseYAMLBackupPath() string { return filepath.Join(c.dataDir, "base.yaml.bak") }
func (c *Controller) runtimeStatePath() string   { return filepath.Join(c.dataDir, "runtime_state.json") }

func (c *Controller) loadPersisted() {
	if c.dataDir == "" {
		return
	}
	if raw, err := os.ReadFile(c.accountPath()); err == nil {
		_ = json.Unmarshal(raw, &c.account)
		if len(c.account.Groups) > 0 {
			c.groups = c.account.Groups
		}
	}
	c.loadUpdateConfigLocked()

	// Restore runtime preferences & clean up dirty system proxies left by a previous crash.
	var rt persistedRuntimeState
	cleanedSysProxy := false
	if raw, err := os.ReadFile(c.runtimeStatePath()); err == nil {
		if json.Unmarshal(raw, &rt) == nil {
			if rt.Mode == string(v1.ModeRule) || rt.Mode == string(v1.ModeGlobal) {
				c.mode = v1.ProxyMode(rt.Mode)
			}
			if !c.mobileMode && (rt.TunnelMode == string(v1.TunnelSystemProxy) || rt.TunnelMode == string(v1.TunnelTUN)) {
				c.tunnelMode = v1.TunnelMode(rt.TunnelMode)
			}
			if rt.SelectedNode != "" {
				c.selectedNode = rt.SelectedNode
			}
			if len(rt.SysProxyServices) > 0 {
				if err := c.sysProxy.DisableServices(rt.SysProxyServices); err != nil {
					log.Printf("engine: crash cleanup of system proxy failed: %v", err)
				}
				cleanedSysProxy = true
				rt.SysProxyServices = nil
				if data, err := json.MarshalIndent(rt, "", "  "); err == nil {
					_ = writeFileAtomicOwned(c.runtimeStatePath(), data, 0o600, c.ownerUID)
				}
			}
		}
	}
	if !c.mobileMode {
		if !cleanedSysProxy {
			if err := c.sysProxy.Disable(); err != nil {
				log.Printf("engine: startup residual system proxy cleanup failed: %v", err)
			}
		}
		if stopper, ok := c.kernel.(staleRemoteStopper); ok {
			stopper.StopStaleRemote()
		}
	}

	// Load base.yaml with automatic fallback to base.yaml.bak if corrupt, invalid, or missing.
	setKernelTUNTarget(c.kernel, false)
	loadedYAML := false
	if raw, err := os.ReadFile(c.baseYAMLPath()); err == nil && len(raw) > 0 {
		if compiled, err := overlay.Compile(raw, overlay.Options{Mode: string(c.mode), MixedPort: c.mixedPort}); err == nil {
			if groups, gerr := sub.GroupNodes(raw); gerr == nil && len(groups) > 0 && (c.mobileMode || c.kernel.Validate(compiled) == nil) {
				c.baseYAML = raw
				loadedYAML = true
			}
		}
	}
	if !loadedYAML {
		if raw, err := os.ReadFile(c.baseYAMLBackupPath()); err == nil && len(raw) > 0 {
			c.baseYAML = raw
			loadedYAML = true
			log.Printf("engine: restored base.yaml from backup")
		}
	}
	if loadedYAML && len(c.groups) == 0 {
		if groups, err := sub.GroupNodes(c.baseYAML); err == nil {
			c.groups = groups
		}
	}
	c.normalizeSelectedNodeLocked()
}

func (c *Controller) saveAccountLocked() {
	if c.dataDir == "" {
		return
	}
	if raw, err := json.MarshalIndent(c.account, "", "  "); err == nil {
		if err := writeFileAtomicOwned(c.accountPath(), raw, 0o600, c.ownerUID); err != nil {
			log.Printf("engine: save account.json failed: %v", err)
		}
	}
}

func (c *Controller) saveBaseYAMLLocked(prev []byte) {
	if c.dataDir == "" || len(c.baseYAML) == 0 {
		return
	}
	if len(prev) > 0 {
		_ = writeFileAtomicOwned(c.baseYAMLBackupPath(), prev, 0o600, c.ownerUID)
	}
	if err := writeFileAtomicOwned(c.baseYAMLPath(), c.baseYAML, 0o600, c.ownerUID); err != nil {
		log.Printf("engine: save base.yaml failed: %v", err)
	}
}

func (c *Controller) saveRuntimeStateLocked() {
	if c.dataDir == "" {
		return
	}
	var dirtyServices []string
	if c.connected && c.tunnelMode == v1.TunnelSystemProxy {
		dirtyServices = c.sysProxy.TouchedServices()
	}
	rt := persistedRuntimeState{
		Mode:             string(c.mode),
		TunnelMode:       string(c.tunnelMode),
		SelectedNode:     c.selectedNode,
		WasConnected:     c.connected,
		SysProxyServices: dirtyServices,
	}
	if raw, err := json.MarshalIndent(rt, "", "  "); err == nil {
		if err := writeFileAtomicOwned(c.runtimeStatePath(), raw, 0o600, c.ownerUID); err != nil {
			log.Printf("engine: save runtime_state.json failed: %v", err)
		}
	}
}

func (c *Controller) nodeExistsLocked(name string) bool {
	if name == "" {
		return false
	}
	for _, g := range c.groups {
		for _, n := range g.Nodes {
			if n.Name == name {
				return true
			}
		}
	}
	return false
}

func (c *Controller) normalizeSelectedNodeLocked() {
	if len(c.groups) == 0 {
		return
	}
	if c.nodeExistsLocked(c.selectedNode) {
		return
	}
	for _, g := range c.groups {
		if len(g.Nodes) > 0 {
			c.selectedNode = g.Nodes[0].Name
			return
		}
	}
}

func (c *Controller) syncGlobalGroupLocked(nodeName string) {
	if err := c.kernel.SelectProxy(globalProxyGroup, nodeName); err != nil {
		if err2 := c.kernel.SelectProxy(globalProxyGroup, v1.DefaultProxyGroup); err2 != nil {
			log.Printf("engine: sync %s group failed: %v", globalProxyGroup, err2)
		}
	}
}

func (c *Controller) reapplySelectedNodeLocked() {
	c.normalizeSelectedNodeLocked()
	if c.selectedNode == "" {
		return
	}
	if err := c.kernel.SelectProxy(v1.DefaultProxyGroup, c.selectedNode); err != nil {
		log.Printf("engine: reapply selected node %q failed: %v", c.selectedNode, err)
	}
	c.syncGlobalGroupLocked(c.selectedNode)
}

// StartBackground launches Proxy Guard (10s) and subscription auto-refresh (15m)
// loops until ctx is canceled. In MobileMode, desktop Proxy Guard, the 15s forced
// startup refresh, and the background update-check loop are skipped to avoid
// memory spikes inside restricted VPN extensions.
func (c *Controller) StartBackground(ctx context.Context) {
	if !c.mobileMode {
		// Proxy Guard: detects Wi-Fi/SSID changes that clear macOS system proxy settings.
		// Serialized via sysProxyMu so it can never race with Disconnect() and re-enable the proxy.
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			guardOnce := func() {
				c.sysProxyMu.Lock()
				defer c.sysProxyMu.Unlock()
				c.mu.Lock()
				shouldGuard := c.connected && c.tunnelMode == v1.TunnelSystemProxy
				port := c.mixedPort
				ov := c.tsMgr.ActiveOverlay()
				isSystemTS := ov != nil && ov.Driver == string(v1.DriverSystem)
				c.mu.Unlock()
				if !shouldGuard {
					return
				}
				reapplied, err := c.sysProxy.EnsureApplied("127.0.0.1", port, sysproxy.DefaultBypassDomains(isSystemTS))
				if err != nil {
					log.Printf("proxy-guard: check failed: %v", err)
				} else if reapplied {
					log.Printf("proxy-guard: re-applied system proxy after OS network drift")
					c.mu.Lock()
					c.saveRuntimeStateLocked()
					c.mu.Unlock()
				}
			}
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					guardOnce()
				}
			}
		}()
	}

	// Auto-refresh bound subscription metadata, live runtime JSON, and config (ETag/304).
	// Skipped entirely in mobile mode: a refresh inside the iOS packet-tunnel
	// extension downloads + parses the full subscription and Reload()s mihomo
	// (ApplyConfig over every rule/provider) under the 50 MiB Jetsam ceiling.
	// The host app refreshes while it is open; the extension only serves traffic.
	if c.mobileMode {
		return
	}
	go func() {
		refreshOnce := func(forceCheck bool) {
			c.mu.Lock()
			bound := c.account.Token != ""
			interval := c.account.UpdateIntervalSecs
			lastRefresh := c.account.LastRefreshUnix
			c.mu.Unlock()
			if !bound {
				return
			}
			if !forceCheck {
				if interval <= 0 {
					interval = 3600
				} else if interval < 300 {
					interval = 300
				}
				if time.Now().Unix()-lastRefresh < int64(interval) {
					return
				}
			}
			rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if _, err := c.RefreshAccount(rctx); err != nil {
				log.Printf("auto-refresh: failed: %v", err)
			}
			cancel()
		}

		if !c.mobileMode {
			// Sync once shortly after launch so live runtime JSON is always fresh.
			startupTimer := time.NewTimer(15 * time.Second)
			select {
			case <-ctx.Done():
				startupTimer.Stop()
				return
			case <-startupTimer.C:
				refreshOnce(true)
			}
		}

		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refreshOnce(false)
			}
		}
	}()

	if !c.mobileMode {
		c.startUpdateLoop(ctx)
	}
}

// Subscribe registers a callback invoked after state mutations.
func (c *Controller) Subscribe(fn func(v1.StateSnapshot)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listeners = append(c.listeners, fn)
}

func (c *Controller) notify(snap v1.StateSnapshot) {
	c.mu.Lock()
	cbs := append([]func(v1.StateSnapshot){}, c.listeners...)
	c.mu.Unlock()
	for _, fn := range cbs {
		fn(snap)
	}
}

// Version returns version metadata for core.version.
func (c *Controller) Version() v1.VersionInfo {
	return v1.VersionInfo{
		CoreVersion:      CoreVersion,
		ProtocolVersion:  v1.Version,
		MinMihomoVersion: v1.MinMihomoVersion,
		KernelMode:       c.kernel.Mode(),
		BinarySHA256:     kernelrpc.ExecutableSHA256(),
		PID:              os.Getpid(),
	}
}

// Snapshot returns the current StateSnapshot.
func (c *Controller) Snapshot() v1.StateSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

func (c *Controller) snapshotLocked() v1.StateSnapshot {
	tsList := c.tsMgr.List()
	tray := v1.TrayOff
	if c.connected {
		if tsList.ActiveID != "" {
			tray = v1.TrayProxyTailnet
		} else {
			tray = v1.TrayProxy
		}
	}
	groups := c.groups
	if groups == nil {
		groups = []v1.NodeGroup{}
	}
	tailnets := tsList.Profiles
	if tailnets == nil {
		tailnets = []v1.TailnetProfile{}
	}
	daily := c.account.DailyTraffic
	if daily == nil {
		daily = []v1.DailyTrafficPoint{}
	}
	var ann *v1.AnnouncementInfo
	if c.account.Announcement != nil && !sub.IsAnnouncementExpired(c.account.Announcement.ExpiresAt) {
		copyAnn := *c.account.Announcement
		ann = &copyAnn
	}
	return v1.StateSnapshot{
		Connected:     c.connected,
		TrayState:     tray,
		Mode:          c.mode,
		TunnelMode:    c.tunnelMode,
		TunPrivileged: c.kernel.Privileged(),
		SelectedNode:  c.selectedNode,
		Account: v1.AccountInfo{
			Bound:              c.account.Token != "",
			Code:               c.account.Code,
			ExpiresAt:          c.account.ExpiresAt,
			BaseURL:            c.account.BaseURL,
			Service:            c.account.Service,
			PortalURL:          c.account.PortalURL,
			DelayTestURL:       c.account.DelayTestURL,
			Title:              c.account.Title,
			ConfigETag:         c.account.ConfigETag,
			UpdateIntervalSecs: c.account.UpdateIntervalSecs,
			LastRefreshUnix:    c.account.LastRefreshUnix,
			Quota:              c.account.Quota,
			DailyTraffic:       daily,
		},
		Groups:          groups,
		Tailnets:        tailnets,
		ActiveTailnetID: tsList.ActiveID,
		SystemTSAvail:   tsList.SystemAvailable,
		Update:          c.updateInfoLocked(),
		Announcement:    ann,
		Helper:          kernelHelperStatus(c.kernel),
		LastError:       c.lastError,
		UpdatedAtUnix:   time.Now().Unix(),
	}
}

// SetTunFD sets the active host-owned TUN file descriptor for mobile FD handoff mode.
func (c *Controller) SetTunFD(fd int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tunFD = fd
}

func (c *Controller) useLocalMixedProxyLocked() bool {
	return c.connected && (c.tunnelMode == v1.TunnelSystemProxy || c.mobileMode)
}

func (c *Controller) compileWithLocked(baseYAML []byte, mode v1.ProxyMode, tunnelMode v1.TunnelMode) ([]byte, error) {
	if len(baseYAML) == 0 {
		return nil, fmt.Errorf("no subscription config cached; bind an account first")
	}
	return overlay.Compile(baseYAML, overlay.Options{
		Mode:           string(mode),
		MixedPort:      c.mixedPort,
		EnableTUN:      tunnelMode == v1.TunnelTUN,
		TunFD:          c.tunFD,
		ControllerAddr: c.controllerAddr,
		ActiveTailnet:  c.tsMgr.ActiveOverlay(),
	})
}

func (c *Controller) compileLocked() ([]byte, error) {
	return c.compileWithLocked(c.baseYAML, c.mode, c.tunnelMode)
}

func dedupeBases(primary string, extras ...[]string) []string {
	seen := map[string]struct{}{}
	normPrimary := strings.TrimRight(strings.TrimSpace(primary), "/")
	if normPrimary != "" {
		seen[strings.ToLower(normPrimary)] = struct{}{}
	}
	out := []string{}
	for _, list := range extras {
		for _, raw := range list {
			cand := strings.TrimRight(strings.TrimSpace(raw), "/")
			if cand == "" {
				continue
			}
			key := strings.ToLower(cand)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, cand)
		}
	}
	return out
}

func (c *Controller) localProxyURL() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.useLocalMixedProxyLocked() {
		return fmt.Sprintf("http://127.0.0.1:%d", c.mixedPort)
	}
	return ""
}

// BindAccount signs in natively via /chaka/bootstrap + /chaka/config (ETag/304),
// transparently adopting server-pushed api_base migrations (and 308 redirects)
// and validating the candidate config before swapping live state.
func (c *Controller) BindAccount(ctx context.Context, input string) (v1.StateSnapshot, error) {
	parsed, err := sub.ParseSubURL(input)
	if err != nil {
		return c.Snapshot(), err
	}
	return c.bindSubscription(ctx, parsed, nil)
}

func (c *Controller) bindSubscription(ctx context.Context, parsed sub.ParsedSubscription, existingFallbacks []string) (v1.StateSnapshot, error) {
	proxyURL := c.localProxyURL()

	c.mu.Lock()
	prevETag := ""
	if c.account.Token == parsed.Token && len(c.baseYAML) > 0 {
		prevETag = c.account.ConfigETag
	}
	c.mu.Unlock()

	activeSub := parsed
	var nextAccount persistedAccount
	var nextYAML []byte
	var nextGroups []v1.NodeGroup
	yamlChanged := false

	boot, bootErr := c.subClient.FetchBootstrapWithProxy(ctx, activeSub, proxyURL)
	if bootErr == nil {
		oldBase := activeSub.BaseURL
		if boot.EffectiveBase != "" && !strings.EqualFold(boot.EffectiveBase, activeSub.BaseURL) {
			activeSub.BaseURL = boot.EffectiveBase
			activeSub.URL = fmt.Sprintf("%s/sub/%s/%s", activeSub.BaseURL, activeSub.Token, sub.DefaultAliasFile)
		}

		// Server-pushed api_base migration: probe the new origin first before committing.
		if boot.APIBase != "" && !strings.EqualFold(boot.APIBase, activeSub.BaseURL) {
			candidateSub := sub.ParsedSubscription{
				BaseURL: boot.APIBase,
				Token:   activeSub.Token,
				URL:     fmt.Sprintf("%s/sub/%s/%s", boot.APIBase, activeSub.Token, sub.DefaultAliasFile),
			}
			probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			migratedBoot, probeErr := c.subClient.FetchBootstrapWithProxy(probeCtx, candidateSub, proxyURL)
			cancel()
			if probeErr == nil {
				oldBase = activeSub.BaseURL
				activeSub = candidateSub
				if migratedBoot.EffectiveBase != "" {
					activeSub.BaseURL = migratedBoot.EffectiveBase
					activeSub.URL = fmt.Sprintf("%s/sub/%s/%s", activeSub.BaseURL, activeSub.Token, sub.DefaultAliasFile)
				}
				boot = migratedBoot
			} else {
				log.Printf("engine: api_base migration probe to %s failed, keeping %s: %v", boot.APIBase, activeSub.BaseURL, probeErr)
			}
		}

		fallbacks := dedupeBases(activeSub.BaseURL, boot.FallbackBases, []string{oldBase}, existingFallbacks)
		activeSub.ConfigURL = boot.ConfigURL

		cfgRes, err := c.subClient.FetchConfigWithProxy(ctx, activeSub, prevETag, proxyURL)
		if err != nil {
			return c.Snapshot(), err
		}
		if cfgRes.EffectiveBase != "" && !strings.EqualFold(cfgRes.EffectiveBase, activeSub.BaseURL) {
			prev := activeSub.BaseURL
			activeSub.BaseURL = cfgRes.EffectiveBase
			fallbacks = dedupeBases(activeSub.BaseURL, fallbacks, []string{prev})
		}

		nextGroups = boot.Groups
		etag := boot.ConfigETag
		if cfgRes.ETag != "" {
			etag = cfgRes.ETag
		}
		title := boot.Brand
		if title == "" {
			title = "Chaka"
		}
		nextAccount = persistedAccount{
			BaseURL:            activeSub.BaseURL,
			FallbackBases:      fallbacks,
			Service:            boot.Service,
			ConfigURL:          boot.ConfigURL,
			DiagPingURL:        boot.DiagPingURL,
			DelayTestURL:       boot.DelayTestURL,
			PortalURL:          boot.PortalURL,
			Token:              activeSub.Token,
			Code:               boot.Code,
			ExpiresAt:          boot.ExpiresAt,
			Title:              title,
			ConfigETag:         etag,
			UpdateIntervalSecs: boot.UpdateIntervalSecs,
			LastRefreshUnix:    boot.FetchedAtUnix,
			Quota:              boot.Quota,
			DailyTraffic:       boot.DailyTraffic,
			Groups:             boot.Groups,
			ClientUpdate:       boot.ClientUpdate,
			Announcement:       boot.Announcement,
		}
		if !cfgRes.NotModified && len(cfgRes.BaseYAML) > 0 {
			nextYAML = cfgRes.BaseYAML
			yamlChanged = true
		}
	} else {
		res, err := c.subClient.FetchWithProxy(ctx, activeSub, proxyURL)
		if err != nil {
			return c.Snapshot(), err
		}
		oldBase := activeSub.BaseURL
		if res.EffectiveBase != "" && !strings.EqualFold(res.EffectiveBase, activeSub.BaseURL) {
			activeSub.BaseURL = res.EffectiveBase
		}
		fallbacks := dedupeBases(activeSub.BaseURL, []string{oldBase}, existingFallbacks)
		nextGroups = res.Groups
		nextYAML = res.BaseYAML
		yamlChanged = true
		nextAccount = persistedAccount{
			BaseURL:            activeSub.BaseURL,
			FallbackBases:      fallbacks,
			Token:              activeSub.Token,
			Title:              res.Title,
			UpdateIntervalSecs: res.UpdateIntervalSecs,
			LastRefreshUnix:    res.FetchedAtUnix,
			Quota:              res.Quota,
			Groups:             res.Groups,
		}
	}

	c.mu.Lock()
	var compiledCandidate []byte
	var err error
	if yamlChanged {
		compiledCandidate, err = c.compileWithLocked(nextYAML, c.mode, c.tunnelMode)
		if err != nil {
			c.mu.Unlock()
			return c.Snapshot(), err
		}
		if !(c.mobileMode && c.connected) {
			if err := c.kernel.Validate(compiledCandidate); err != nil {
				c.mu.Unlock()
				return c.Snapshot(), fmt.Errorf("downloaded config failed validation: %w", err)
			}
		}
	}

	prevYAML := c.baseYAML
	prevAccount := c.account
	prevGroups := c.groups
	prevSelected := c.selectedNode

	c.account = nextAccount
	if yamlChanged {
		c.baseYAML = nextYAML
	}
	c.groups = nextGroups
	c.normalizeSelectedNodeLocked()

	var reloadErr error
	if c.connected && yamlChanged {
		if reloadErr = c.kernel.Reload(compiledCandidate); reloadErr != nil {
			// Roll back cleanly to last known good config & metadata.
			c.baseYAML = prevYAML
			c.account = prevAccount
			c.groups = prevGroups
			c.selectedNode = prevSelected
			c.lastError = reloadErr.Error()
			snap := c.snapshotLocked()
			c.mu.Unlock()
			c.notify(snap)
			return snap, reloadErr
		}
		c.reapplySelectedNodeLocked()
	}

	c.lastError = ""
	c.saveAccountLocked()
	if yamlChanged {
		c.saveBaseYAMLLocked(prevYAML)
	}
	c.saveRuntimeStateLocked()
	updateMetaChanged := !clientUpdateMetaEqual(prevAccount.ClientUpdate, c.account.ClientUpdate)
	shouldAsyncUpdate := c.autoCheckEnabledLocked() && c.hasAnyUpdateSourceLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	if shouldAsyncUpdate {
		forceUpdate := updateMetaChanged
		go func() {
			uctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if _, err := c.CheckUpdate(uctx, v1.CheckUpdateParams{Force: forceUpdate}); err != nil {
				log.Printf("engine: post-sync update check failed: %v", err)
			}
		}()
	}
	return snap, nil
}

func clientUpdateMetaEqual(a, b sub.ClientUpdateMeta) bool {
	if a.FeedURL != b.FeedURL || a.LatestVersion != b.LatestVersion || a.MinVersion != b.MinVersion ||
		a.DownloadURL != b.DownloadURL || a.NotesURL != b.NotesURL || len(a.FallbackFeedURLs) != len(b.FallbackFeedURLs) {
		return false
	}
	for i := range a.FallbackFeedURLs {
		if a.FallbackFeedURLs[i] != b.FallbackFeedURLs[i] {
			return false
		}
	}
	return true
}

// RefreshAccount re-fetches the bound subscription, trying fallback origins in order.
func (c *Controller) RefreshAccount(ctx context.Context) (v1.StateSnapshot, error) {
	c.mu.Lock()
	base, tok := c.account.BaseURL, c.account.Token
	fbs := append([]string(nil), c.account.FallbackBases...)
	c.mu.Unlock()
	if tok == "" {
		return c.Snapshot(), fmt.Errorf("no account bound")
	}

	candidates := append([]string{base}, dedupeBases(base, fbs)...)
	var lastErr error
	for _, cand := range candidates {
		norm := strings.TrimRight(strings.TrimSpace(cand), "/")
		if norm == "" {
			continue
		}
		parsed := sub.ParsedSubscription{
			BaseURL: norm,
			Token:   tok,
			URL:     fmt.Sprintf("%s/sub/%s/%s", norm, tok, sub.DefaultAliasFile),
		}
		snap, err := c.bindSubscription(ctx, parsed, candidates)
		if err == nil {
			return snap, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no server address configured; sign in again with your full personal link")
	}
	return c.Snapshot(), lastErr
}

func (c *Controller) syncSysProxyLocked() error {
	if c.connected && c.tunnelMode == v1.TunnelSystemProxy {
		ov := c.tsMgr.ActiveOverlay()
		isSystemTS := ov != nil && ov.Driver == string(v1.DriverSystem)
		return c.sysProxy.Enable("127.0.0.1", c.mixedPort, sysproxy.DefaultBypassDomains(isSystemTS))
	}
	return c.sysProxy.Disable()
}

// UnbindAccount clears credentials and disconnects the proxy cleanly.
func (c *Controller) UnbindAccount() v1.StateSnapshot {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	c.mu.Lock()
	wasTUN := c.connected && c.tunnelMode == v1.TunnelTUN && !c.mobileMode
	c.connected = false
	c.tunFD = 0
	_ = c.syncSysProxyLocked()
	c.saveRuntimeStateLocked()
	_ = c.kernel.Stop()
	c.account = persistedAccount{}
	c.baseYAML = nil
	c.groups = nil
	c.selectedNode = ""
	c.lastError = ""
	c.resetBackendUpdateStateLocked()
	if c.dataDir != "" {
		_ = os.Remove(c.accountPath())
		_ = os.Remove(c.baseYAMLPath())
		_ = os.Remove(c.baseYAMLBackupPath())
	}
	c.saveRuntimeStateLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	if wasTUN {
		kernelrpc.FlushSystemDNSCache()
	}
	c.logf(diaglog.LevelInfo, "core", "account unbound (wasTUN=%v)", wasTUN)
	c.notify(snap)
	return snap
}

// Connect compiles, validates, and starts the kernel, preserving selectedNode.
func (c *Controller) Connect() (v1.StateSnapshot, error) {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	c.mu.Lock()
	if c.mobileMode && c.tunFD <= 0 {
		err := fmt.Errorf("VPN tunnel interface not ready")
		c.lastError = err.Error()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		c.logf(diaglog.LevelError, "core", "connect rejected: %v", err)
		return snap, err
	}
	setKernelTUNTarget(c.kernel, c.tunnelMode == v1.TunnelTUN)
	if !c.mobileMode && c.tunnelMode == v1.TunnelTUN && !c.kernel.Privileged() {
		err := fmt.Errorf("TUN mode requires the privileged Chaka helper service")
		c.lastError = err.Error()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		c.logf(diaglog.LevelError, "core", "connect rejected: %v", err)
		return snap, err
	}
	cfg, err := c.compileLocked()
	if err != nil {
		c.lastError = err.Error()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		c.logf(diaglog.LevelError, "core", "compile config failed: %v", err)
		return snap, err
	}
	if !c.mobileMode {
		if err := c.kernel.Validate(cfg); err != nil {
			c.lastError = err.Error()
			snap := c.snapshotLocked()
			c.mu.Unlock()
			c.logf(diaglog.LevelError, "core", "validate config failed: %v", err)
			return snap, err
		}
	}
	if err := c.kernel.Start(cfg); err != nil {
		c.lastError = err.Error()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		c.logf(diaglog.LevelError, "core", "kernel start failed: %v", err)
		return snap, err
	}
	c.connected = true
	c.reapplySelectedNodeLocked()
	if spErr := c.syncSysProxyLocked(); spErr != nil {
		c.lastError = spErr.Error()
		c.logf(diaglog.LevelWarn, "sysproxy", "enable failed: %v", spErr)
	} else {
		c.lastError = ""
		if c.tunnelMode == v1.TunnelSystemProxy && !c.mobileMode {
			c.logf(diaglog.LevelInfo, "sysproxy", "system proxy enabled on 127.0.0.1:%d", c.mixedPort)
		}
	}
	c.saveRuntimeStateLocked()
	shouldAsyncUpdate := !c.mobileMode && c.autoCheckEnabledLocked() && c.hasAnyUpdateSourceLocked()
	connMode, connTunnel, connNode := c.mode, c.tunnelMode, c.selectedNode
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.logf(diaglog.LevelInfo, "core", "connected (mode=%s, tunnel=%s, node=%s)", connMode, connTunnel, connNode)
	c.notify(snap)
	if shouldAsyncUpdate {
		go func() {
			uctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if _, err := c.CheckUpdate(uctx, v1.CheckUpdateParams{Force: false}); err != nil {
				log.Printf("engine: post-bind update check failed: %v", err)
			}
		}()
	}
	return snap, nil
}

// Disconnect stops the kernel cleanly and restores OS system proxy state.
func (c *Controller) Disconnect() v1.StateSnapshot {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	c.mu.Lock()
	wasConnected := c.connected
	wasTUN := c.connected && c.tunnelMode == v1.TunnelTUN && !c.mobileMode
	c.connected = false
	c.tunFD = 0
	if spErr := c.syncSysProxyLocked(); spErr != nil {
		c.logf(diaglog.LevelWarn, "sysproxy", "disable failed: %v", spErr)
	}
	c.saveRuntimeStateLocked()
	if stopErr := c.kernel.Stop(); stopErr != nil {
		c.logf(diaglog.LevelWarn, "core", "kernel stop error: %v", stopErr)
	}
	c.saveRuntimeStateLocked()
	chownTreeIfRoot(c.dataDir, c.ownerUID)
	snap := c.snapshotLocked()
	c.mu.Unlock()
	if wasTUN {
		kernelrpc.FlushSystemDNSCache()
	}
	if wasConnected {
		c.logf(diaglog.LevelInfo, "core", "disconnected (wasTUN=%v)", wasTUN)
	}
	c.notify(snap)
	return snap
}

// SetMode updates proxy routing mode (fast in-place swap) and/or tunnel capture mode
// (two-phase validated reload with rollback).
func (c *Controller) SetMode(p v1.SetModeParams) (v1.StateSnapshot, error) {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	c.mu.Lock()
	prevMode := c.mode
	prevTunnel := c.tunnelMode
	nextMode := prevMode
	nextTunnel := prevTunnel

	if p.Mode != "" {
		if p.Mode != v1.ModeRule && p.Mode != v1.ModeGlobal {
			c.mu.Unlock()
			return c.Snapshot(), fmt.Errorf("invalid mode %q", p.Mode)
		}
		nextMode = p.Mode
	}
	if p.TunnelMode != "" {
		if p.TunnelMode != v1.TunnelSystemProxy && p.TunnelMode != v1.TunnelTUN {
			c.mu.Unlock()
			return c.Snapshot(), fmt.Errorf("invalid tunnelMode %q", p.TunnelMode)
		}
		if p.TunnelMode == v1.TunnelTUN && !c.kernel.Privileged() {
			err := fmt.Errorf("TUN mode requires the privileged Chaka helper service")
			c.lastError = err.Error()
			snap := c.snapshotLocked()
			c.mu.Unlock()
			c.logf(diaglog.LevelWarn, "core", "setMode rejected: %v", err)
			return snap, err
		}
		nextTunnel = p.TunnelMode
	}

	modeOnly := (nextTunnel == prevTunnel) && (nextMode != prevMode)
	var err error
	if c.connected && modeOnly {
		if err = c.kernel.SetModeFast(string(nextMode)); err == nil {
			c.mode = nextMode
			c.reapplySelectedNodeLocked()
			_ = c.kernel.CloseAllConnections()
		}
	} else if c.connected && (nextTunnel != prevTunnel || nextMode != prevMode) {
		var cfg []byte
		if cfg, err = c.compileWithLocked(c.baseYAML, nextMode, nextTunnel); err == nil {
			setKernelTUNTarget(c.kernel, nextTunnel == v1.TunnelTUN)
			if err = c.kernel.Validate(cfg); err == nil {
				if err = c.kernel.Reload(cfg); err == nil {
					c.mode = nextMode
					c.tunnelMode = nextTunnel
					c.reapplySelectedNodeLocked()
					if spErr := c.syncSysProxyLocked(); spErr != nil {
						err = spErr
					}
				}
			}
			if err != nil {
				setKernelTUNTarget(c.kernel, prevTunnel == v1.TunnelTUN)
			}
		}
	} else {
		c.mode = nextMode
		c.tunnelMode = nextTunnel
		setKernelTUNTarget(c.kernel, nextTunnel == v1.TunnelTUN)
	}

	if err != nil {
		c.lastError = err.Error()
		c.logf(diaglog.LevelError, "core", "setMode(%s/%s) failed: %v", nextMode, nextTunnel, err)
	} else {
		c.lastError = ""
		c.logf(diaglog.LevelInfo, "core", "mode updated: %s/%s", nextMode, nextTunnel)
	}
	c.saveRuntimeStateLocked()
	leftTUN := prevTunnel == v1.TunnelTUN && nextTunnel == v1.TunnelSystemProxy && err == nil
	snap := c.snapshotLocked()
	c.mu.Unlock()
	if leftTUN {
		kernelrpc.FlushSystemDNSCache()
	}
	c.notify(snap)
	return snap, err
}

// SelectNode picks the active node (works both connected and disconnected) and
// closes stale connections when connected so traffic switches immediately.
func (c *Controller) SelectNode(p v1.SelectNodeParams) (v1.StateSnapshot, error) {
	group := p.Group
	if group == "" {
		group = v1.DefaultProxyGroup
	}
	c.mu.Lock()
	if len(c.groups) > 0 && !c.nodeExistsLocked(p.Node) {
		c.mu.Unlock()
		return c.Snapshot(), fmt.Errorf("node %q not found", p.Node)
	}
	if c.connected {
		if err := c.kernel.SelectProxy(group, p.Node); err != nil {
			c.mu.Unlock()
			return c.Snapshot(), err
		}
		if group == v1.DefaultProxyGroup {
			c.syncGlobalGroupLocked(p.Node)
		}
		_ = c.kernel.CloseAllConnections()
	}
	c.selectedNode = p.Node
	c.saveRuntimeStateLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, nil
}

// TestDelays probes latency for requested nodes (or all known nodes) concurrently.
func (c *Controller) TestDelays(p v1.TestDelaysParams) v1.DelayReport {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	return c.TestDelaysContext(ctx, p)
}

// TestDelaysContext probes latency with a bounded worker pool honoring ctx.
func (c *Controller) TestDelaysContext(ctx context.Context, p v1.TestDelaysParams) v1.DelayReport {
	url := strings.TrimSpace(p.URL)
	c.mu.Lock()
	if url == "" {
		url = strings.TrimSpace(c.account.DelayTestURL)
	}
	if url == "" {
		url = "https://www.gstatic.com/generate_204"
	}
	nodes := append([]string(nil), p.Nodes...)
	if len(nodes) == 0 {
		for _, g := range c.groups {
			for _, n := range g.Nodes {
				nodes = append(nodes, n.Name)
			}
		}
	}
	c.mu.Unlock()

	delays := make(map[string]int, len(nodes))
	if len(nodes) == 0 {
		return v1.DelayReport{Delays: delays}
	}

	const maxWorkers = 6
	workers := maxWorkers
	if len(nodes) < workers {
		workers = len(nodes)
	}
	jobs := make(chan string, len(nodes))
	for _, name := range nodes {
		jobs <- name
	}
	close(jobs)

	var resMu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for name := range jobs {
				if ctx.Err() != nil {
					resMu.Lock()
					delays[name] = -1
					resMu.Unlock()
					continue
				}
				d, err := c.kernel.Delay(name, url)
				resMu.Lock()
				if err != nil {
					delays[name] = -1
				} else {
					delays[name] = d
				}
				resMu.Unlock()
			}
		}()
	}
	wg.Wait()
	return v1.DelayReport{Delays: delays}
}

// ReconcileNetwork refreshes OS proxy settings and DNS response cache after
// sleep/wake or physical interface changes without tearing down active TUN
// interfaces or dropping live connections.
func (c *Controller) ReconcileNetwork(ctx context.Context) (v1.StateSnapshot, error) {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	c.mu.Lock()
	if !c.connected {
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, nil
	}
	var err error
	c.kernel.FlushDNS()
	if c.tunnelMode == v1.TunnelSystemProxy {
		err = c.syncSysProxyLocked()
		if err != nil {
			c.lastError = err.Error()
		} else {
			c.lastError = ""
		}
		c.saveRuntimeStateLocked()
	} else {
		// In TUN mode, mihomo's auto-detect-interface handles physical transitions
		// natively; reloading or closing connections breaks every live stream.
		c.lastError = ""
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, err
}

// SetTailnetLoginDriver overrides the interactive OAuth login driver (used by tests).
func (c *Controller) SetTailnetLoginDriver(d tailscale.LoginDriver) {
	c.tsMgr.SetLoginDriver(d)
}

// TailnetList lists embedded + discovered desktop system Tailnet profiles.
func (c *Controller) TailnetList() v1.TailnetListResult {
	return c.tsMgr.List()
}

// AddEmbeddedTailnet adds an isolated tsnet profile.
func (c *Controller) AddEmbeddedTailnet(p v1.AddEmbeddedTailnetParams) (v1.TailnetProfile, error) {
	prof, err := c.tsMgr.AddEmbedded(p)
	if err == nil {
		c.notify(c.Snapshot())
	}
	return prof, err
}

// StartTailnetLogin initiates official Tailscale interactive browser OAuth sign-in.
func (c *Controller) StartTailnetLogin(ctx context.Context, p v1.StartTailnetLoginParams) (v1.TailnetProfile, error) {
	c.mu.Lock()
	proxyAddr := ""
	if c.useLocalMixedProxyLocked() {
		proxyAddr = fmt.Sprintf("127.0.0.1:%d", c.mixedPort)
	}
	c.mu.Unlock()

	prof, err := c.tsMgr.StartOAuthLogin(
		ctx,
		p,
		proxyAddr,
		func() { c.notify(c.Snapshot()) },
		func(profileID string, loginErr error) {
			if loginErr == nil {
				if _, swErr := c.SwitchTailnet(profileID); swErr != nil {
					log.Printf("engine: auto-activate tailnet %s after OAuth failed: %v", profileID, swErr)
				}
				return
			}
			c.notify(c.Snapshot())
		},
	)
	c.notify(c.Snapshot())
	return prof, err
}

// CancelTailnetLogin cancels an in-progress interactive Tailscale sign-in.
func (c *Controller) CancelTailnetLogin(id string) (v1.StateSnapshot, error) {
	err := c.tsMgr.CancelOAuthLogin(id)
	snap := c.Snapshot()
	c.notify(snap)
	return snap, err
}

// RemoveTailnet deletes an embedded profile and reloads if it had been active.
func (c *Controller) RemoveTailnet(id string) (v1.TailnetListResult, error) {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	wasActive := c.tsMgr.ActiveID() == id
	if err := c.tsMgr.Remove(id); err != nil {
		return c.tsMgr.List(), err
	}
	c.mu.Lock()
	if wasActive && c.connected {
		if cfg, err := c.compileLocked(); err == nil {
			if err := c.kernel.Reload(cfg); err == nil {
				c.reapplySelectedNodeLocked()
			}
		}
		_ = c.syncSysProxyLocked()
		c.saveRuntimeStateLocked()
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return c.tsMgr.List(), nil
}

// SwitchTailnet enforces single-active switching with validated reload and rollback.
func (c *Controller) SwitchTailnet(id string) (v1.StateSnapshot, error) {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	prevID := c.tsMgr.ActiveID()
	if _, err := c.tsMgr.Switch(id); err != nil {
		return c.Snapshot(), err
	}
	c.mu.Lock()
	var err error
	if c.connected {
		var cfg []byte
		if cfg, err = c.compileLocked(); err == nil {
			if err = c.kernel.Validate(cfg); err == nil {
				err = c.kernel.Reload(cfg)
			}
		}
		if err != nil {
			_ = c.tsMgr.RestoreActiveID(prevID)
			c.lastError = err.Error()
			snap := c.snapshotLocked()
			c.mu.Unlock()
			c.notify(snap)
			return snap, err
		}
		c.reapplySelectedNodeLocked()
		if spErr := c.syncSysProxyLocked(); spErr != nil {
			err = spErr
		}
	}
	c.lastError = ""
	c.saveRuntimeStateLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, err
}

// DisconnectTailnet deactivates any active Tailnet with validated reload and rollback.
func (c *Controller) DisconnectTailnet() (v1.StateSnapshot, error) {
	c.sysProxyMu.Lock()
	defer c.sysProxyMu.Unlock()
	prevID := c.tsMgr.ActiveID()
	if err := c.tsMgr.Disconnect(); err != nil {
		return c.Snapshot(), err
	}
	c.mu.Lock()
	var err error
	if c.connected {
		var cfg []byte
		if cfg, err = c.compileLocked(); err == nil {
			if err = c.kernel.Validate(cfg); err == nil {
				err = c.kernel.Reload(cfg)
			}
		}
		if err != nil {
			_ = c.tsMgr.RestoreActiveID(prevID)
			c.lastError = err.Error()
			snap := c.snapshotLocked()
			c.mu.Unlock()
			c.notify(snap)
			return snap, err
		}
		c.reapplySelectedNodeLocked()
		if spErr := c.syncSysProxyLocked(); spErr != nil {
			err = spErr
		}
	}
	c.lastError = ""
	c.saveRuntimeStateLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, err
}

// SetTailnetOptions updates options on an embedded profile and reloads if active.
func (c *Controller) SetTailnetOptions(p v1.TailnetOptionsParams) (v1.TailnetProfile, error) {
	prof, err := c.tsMgr.SetOptions(p)
	if err != nil {
		return prof, err
	}
	c.mu.Lock()
	if c.connected && c.tsMgr.ActiveID() == p.ID {
		if cfg, err := c.compileLocked(); err == nil {
			if c.kernel.Validate(cfg) == nil {
				if c.kernel.Reload(cfg) == nil {
					c.reapplySelectedNodeLocked()
				}
			}
		}
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return prof, nil
}

// RunDiag calls /sub/<token>/diag/ping, routing through the local mixed port when
// connected in System Proxy mode so the check verifies the real proxy exit IP.
func (c *Controller) RunDiag(ctx context.Context) v1.DiagResult {
	c.mu.Lock()
	base, tok, diagURL := c.account.BaseURL, c.account.Token, c.account.DiagPingURL
	proxyURL := ""
	if c.useLocalMixedProxyLocked() {
		proxyURL = fmt.Sprintf("http://127.0.0.1:%d", c.mixedPort)
	}
	c.mu.Unlock()
	if tok == "" {
		return v1.DiagResult{OK: false, ErrorMessage: "no account bound"}
	}
	return c.subClient.PingDiagWithProxy(ctx, sub.ParsedSubscription{BaseURL: base, Token: tok, DiagPingURL: diagURL}, proxyURL)
}
