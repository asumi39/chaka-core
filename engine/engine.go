// Package engine orchestrates subscription management, overlay compilation,
// mutually exclusive Tailnet switching, and the embedded mihomo kernel.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/asumi39/chaka-core/overlay"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
	"github.com/asumi39/chaka-core/sub"
	"github.com/asumi39/chaka-core/sysproxy"
	"github.com/asumi39/chaka-core/tailscale"
)

const CoreVersion = "0.1.0"

// Kernel abstracts the embedded mihomo core (v1.19.36+) so M0 runs and tests
// cleanly while M1 wires MetaCubeX/mihomo directly.
type Kernel interface {
	Mode() string
	Privileged() bool
	Start(cfgYAML []byte) error
	Reload(cfgYAML []byte) error
	Stop() error
	SelectProxy(group, name string) error
	Delay(name, url string) (int, error)
}

// StubKernel is an in-memory Kernel implementation for M0 scaffolding and tests.
type StubKernel struct {
	mu       sync.Mutex
	running  bool
	lastYAML []byte
	selected map[string]string
}

func NewStubKernel() *StubKernel {
	return &StubKernel{selected: map[string]string{}}
}

func (s *StubKernel) Mode() string     { return "stub" }
func (s *StubKernel) Privileged() bool { return true }

func (s *StubKernel) Start(cfgYAML []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = true
	s.lastYAML = append([]byte(nil), cfgYAML...)
	return nil
}

func (s *StubKernel) Reload(cfgYAML []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return nil
	}
	s.lastYAML = append([]byte(nil), cfgYAML...)
	return nil
}

func (s *StubKernel) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	return nil
}

func (s *StubKernel) SelectProxy(group, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.selected[group] = name
	return nil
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

type persistedAccount struct {
	BaseURL            string                 `json:"baseUrl,omitempty"`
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
}

// Controller is the single state machine driving desktop IPC and mobile FFI.
type Controller struct {
	mu             sync.Mutex
	dataDir        string
	subClient      *sub.Client
	tsMgr          *tailscale.Manager
	kernel         Kernel
	sysProxy       sysproxy.Manager
	mixedPort      int
	controllerAddr string

	connected    bool
	mode         v1.ProxyMode
	tunnelMode   v1.TunnelMode
	selectedNode string
	account      persistedAccount
	baseYAML     []byte
	groups       []v1.NodeGroup
	lastError    string
	listeners    []func(v1.StateSnapshot)
}

// Options configures a new Controller instance.
type Options struct {
	DataDir        string
	Kernel         Kernel
	SysProxy       sysproxy.Manager
	MixedPort      int
	SubClient      *sub.Client
	SystemTS       *tailscale.SystemDriver
	ControllerAddr string
}

// NewController initializes storage, Tailscale manager, and kernel adapter.
func NewController(opts Options) (*Controller, error) {
	if opts.DataDir != "" {
		if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
			return nil, fmt.Errorf("engine: mkdir dataDir: %w", err)
		}
	}
	if opts.Kernel == nil {
		opts.Kernel = NewStubKernel()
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
	tsMgr, err := tailscale.NewManager(opts.DataDir, opts.SystemTS)
	if err != nil {
		return nil, err
	}
	c := &Controller{
		dataDir:        opts.DataDir,
		subClient:      opts.SubClient,
		tsMgr:          tsMgr,
		kernel:         opts.Kernel,
		sysProxy:       opts.SysProxy,
		mixedPort:      opts.MixedPort,
		controllerAddr: opts.ControllerAddr,
		mode:           v1.ModeRule,
		tunnelMode:     v1.TunnelSystemProxy,
	}
	c.loadPersisted()
	return c, nil
}

func (c *Controller) accountPath() string {
	return filepath.Join(c.dataDir, "account.json")
}

func (c *Controller) baseYAMLPath() string {
	return filepath.Join(c.dataDir, "base.yaml")
}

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
	if raw, err := os.ReadFile(c.baseYAMLPath()); err == nil && len(raw) > 0 {
		c.baseYAML = raw
		if len(c.groups) == 0 {
			if groups, err := sub.GroupNodes(raw); err == nil {
				c.groups = groups
			}
		}
		if c.selectedNode == "" && len(c.groups) > 0 && len(c.groups[0].Nodes) > 0 {
			c.selectedNode = c.groups[0].Nodes[0].Name
		}
	}
}

func (c *Controller) savePersistedLocked() {
	if c.dataDir == "" {
		return
	}
	if raw, err := json.MarshalIndent(c.account, "", "  "); err == nil {
		_ = os.WriteFile(c.accountPath(), raw, 0o600)
	}
	if len(c.baseYAML) > 0 {
		_ = os.WriteFile(c.baseYAMLPath(), c.baseYAML, 0o600)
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
	return v1.StateSnapshot{
		Connected:    c.connected,
		TrayState:    tray,
		Mode:         c.mode,
		TunnelMode:   c.tunnelMode,
		TunPrivileged: c.kernel.Privileged(),
		SelectedNode: c.selectedNode,
		Account: v1.AccountInfo{
			Bound:              c.account.Token != "",
			Code:               c.account.Code,
			ExpiresAt:          c.account.ExpiresAt,
			BaseURL:            c.account.BaseURL,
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
		LastError:       c.lastError,
		UpdatedAtUnix:   time.Now().Unix(),
	}
}

func (c *Controller) compileLocked() ([]byte, error) {
	if len(c.baseYAML) == 0 {
		return nil, fmt.Errorf("no subscription config cached; bind an account first")
	}
	return overlay.Compile(c.baseYAML, overlay.Options{
		Mode:           string(c.mode),
		EnableTUN:      c.tunnelMode == v1.TunnelTUN,
		ControllerAddr: c.controllerAddr,
		ActiveTailnet:  c.tsMgr.ActiveOverlay(),
	})
}

// BindAccount signs in natively via /chaka/bootstrap + /chaka/config (ETag/304),
// falling back cleanly to /asumi.yaml on older panels.
func (c *Controller) BindAccount(ctx context.Context, input string) (v1.StateSnapshot, error) {
	parsed, err := sub.ParseSubURL(input)
	if err != nil {
		return c.Snapshot(), err
	}

	c.mu.Lock()
	prevETag := ""
	if c.account.Token == parsed.Token && len(c.baseYAML) > 0 {
		prevETag = c.account.ConfigETag
	}
	c.mu.Unlock()

	var nextAccount persistedAccount
	var nextYAML []byte
	var nextGroups []v1.NodeGroup
	yamlChanged := false

	boot, bootErr := c.subClient.FetchBootstrap(ctx, parsed)
	if bootErr == nil {
		cfgRes, err := c.subClient.FetchConfig(ctx, parsed, prevETag)
		if err != nil {
			return c.Snapshot(), err
		}
		nextGroups = boot.Groups
		etag := boot.ConfigETag
		if cfgRes.ETag != "" {
			etag = cfgRes.ETag
		}
		nextAccount = persistedAccount{
			BaseURL:            parsed.BaseURL,
			Token:              parsed.Token,
			Code:               boot.Code,
			ExpiresAt:          boot.ExpiresAt,
			Title:              "Chaka",
			ConfigETag:         etag,
			UpdateIntervalSecs: boot.UpdateIntervalSecs,
			LastRefreshUnix:    boot.FetchedAtUnix,
			Quota:              boot.Quota,
			DailyTraffic:       boot.DailyTraffic,
			Groups:             boot.Groups,
		}
		if !cfgRes.NotModified && len(cfgRes.BaseYAML) > 0 {
			nextYAML = cfgRes.BaseYAML
			yamlChanged = true
		}
	} else {
		res, err := c.subClient.Fetch(ctx, parsed)
		if err != nil {
			return c.Snapshot(), err
		}
		nextGroups = res.Groups
		nextYAML = res.BaseYAML
		yamlChanged = true
		nextAccount = persistedAccount{
			BaseURL:            parsed.BaseURL,
			Token:              parsed.Token,
			Title:              res.Title,
			UpdateIntervalSecs: res.UpdateIntervalSecs,
			LastRefreshUnix:    res.FetchedAtUnix,
			Quota:              res.Quota,
			Groups:             res.Groups,
		}
	}

	c.mu.Lock()
	c.account = nextAccount
	if yamlChanged {
		c.baseYAML = nextYAML
	}
	c.groups = nextGroups
	c.lastError = ""
	if c.selectedNode == "" && len(nextGroups) > 0 && len(nextGroups[0].Nodes) > 0 {
		c.selectedNode = nextGroups[0].Nodes[0].Name
	}
	c.savePersistedLocked()
	var reloadErr error
	if c.connected && yamlChanged {
		if cfg, err := c.compileLocked(); err == nil {
			reloadErr = c.kernel.Reload(cfg)
		} else {
			reloadErr = err
		}
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, reloadErr
}

// RefreshAccount re-fetches the currently bound subscription.
func (c *Controller) RefreshAccount(ctx context.Context) (v1.StateSnapshot, error) {
	c.mu.Lock()
	base, tok := c.account.BaseURL, c.account.Token
	c.mu.Unlock()
	if tok == "" {
		return c.Snapshot(), fmt.Errorf("no account bound")
	}
	return c.BindAccount(ctx, fmt.Sprintf("%s/sub/%s/%s", base, tok, sub.DefaultAliasFile))
}

func (c *Controller) syncSysProxyLocked() error {
	if c.connected && c.tunnelMode == v1.TunnelSystemProxy {
		ov := c.tsMgr.ActiveOverlay()
		isSystemTS := ov != nil && ov.Driver == string(v1.DriverSystem)
		return c.sysProxy.Enable("127.0.0.1", c.mixedPort, sysproxy.DefaultBypassDomains(isSystemTS))
	}
	return c.sysProxy.Disable()
}

// UnbindAccount clears credentials and disconnects the proxy.
func (c *Controller) UnbindAccount() v1.StateSnapshot {
	c.mu.Lock()
	_ = c.kernel.Stop()
	c.connected = false
	_ = c.syncSysProxyLocked()
	c.account = persistedAccount{}
	c.baseYAML = nil
	c.groups = nil
	c.selectedNode = ""
	c.lastError = ""
	if c.dataDir != "" {
		_ = os.Remove(c.accountPath())
		_ = os.Remove(c.baseYAMLPath())
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap
}

// Connect compiles the runtime overlay and starts the kernel.
func (c *Controller) Connect() (v1.StateSnapshot, error) {
	c.mu.Lock()
	if c.tunnelMode == v1.TunnelTUN && !c.kernel.Privileged() {
		err := fmt.Errorf("TUN mode requires the privileged Chaka helper service")
		c.lastError = err.Error()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, err
	}
	cfg, err := c.compileLocked()
	if err != nil {
		c.lastError = err.Error()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, err
	}
	if err := c.kernel.Start(cfg); err != nil {
		c.lastError = err.Error()
		snap := c.snapshotLocked()
		c.mu.Unlock()
		return snap, err
	}
	c.connected = true
	if spErr := c.syncSysProxyLocked(); spErr != nil {
		c.lastError = spErr.Error()
	} else {
		c.lastError = ""
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, nil
}

// Disconnect stops the kernel cleanly.
func (c *Controller) Disconnect() v1.StateSnapshot {
	c.mu.Lock()
	_ = c.kernel.Stop()
	c.connected = false
	_ = c.syncSysProxyLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap
}

// SetMode updates proxy routing mode and/or tunnel capture mode and reloads if connected.
func (c *Controller) SetMode(p v1.SetModeParams) (v1.StateSnapshot, error) {
	c.mu.Lock()
	if p.Mode != "" {
		if p.Mode != v1.ModeRule && p.Mode != v1.ModeGlobal {
			c.mu.Unlock()
			return c.Snapshot(), fmt.Errorf("invalid mode %q", p.Mode)
		}
		c.mode = p.Mode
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
			return snap, err
		}
		c.tunnelMode = p.TunnelMode
	}
	var err error
	if c.connected {
		var cfg []byte
		if cfg, err = c.compileLocked(); err == nil {
			err = c.kernel.Reload(cfg)
		}
		if spErr := c.syncSysProxyLocked(); spErr != nil && err == nil {
			err = spErr
		}
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, err
}

// SelectNode picks the active node inside a proxy group.
func (c *Controller) SelectNode(p v1.SelectNodeParams) (v1.StateSnapshot, error) {
	group := p.Group
	if group == "" {
		group = v1.DefaultProxyGroup
	}
	c.mu.Lock()
	if err := c.kernel.SelectProxy(group, p.Node); err != nil {
		c.mu.Unlock()
		return c.Snapshot(), err
	}
	c.selectedNode = p.Node
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, nil
}

// TestDelays probes latency for requested nodes (or all known nodes if empty).
func (c *Controller) TestDelays(p v1.TestDelaysParams) v1.DelayReport {
	url := p.URL
	if url == "" {
		url = "https://www.gstatic.com/generate_204"
	}
	c.mu.Lock()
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
	for _, name := range nodes {
		d, err := c.kernel.Delay(name, url)
		if err != nil {
			delays[name] = -1
		} else {
			delays[name] = d
		}
	}
	return v1.DelayReport{Delays: delays}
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

// RemoveTailnet deletes an embedded profile and reloads if it had been active.
func (c *Controller) RemoveTailnet(id string) (v1.TailnetListResult, error) {
	wasActive := c.tsMgr.ActiveID() == id
	if err := c.tsMgr.Remove(id); err != nil {
		return c.tsMgr.List(), err
	}
	c.mu.Lock()
	if wasActive && c.connected {
		if cfg, err := c.compileLocked(); err == nil {
			_ = c.kernel.Reload(cfg)
		}
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return c.tsMgr.List(), nil
}

// SwitchTailnet enforces single-active switching and atomically reloads the overlay.
func (c *Controller) SwitchTailnet(id string) (v1.StateSnapshot, error) {
	if _, err := c.tsMgr.Switch(id); err != nil {
		return c.Snapshot(), err
	}
	c.mu.Lock()
	var err error
	if c.connected {
		var cfg []byte
		if cfg, err = c.compileLocked(); err == nil {
			err = c.kernel.Reload(cfg)
		}
		if spErr := c.syncSysProxyLocked(); spErr != nil && err == nil {
			err = spErr
		}
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return snap, err
}

// DisconnectTailnet deactivates any active Tailnet and reloads the overlay.
func (c *Controller) DisconnectTailnet() (v1.StateSnapshot, error) {
	if err := c.tsMgr.Disconnect(); err != nil {
		return c.Snapshot(), err
	}
	c.mu.Lock()
	var err error
	if c.connected {
		var cfg []byte
		if cfg, err = c.compileLocked(); err == nil {
			err = c.kernel.Reload(cfg)
		}
		if spErr := c.syncSysProxyLocked(); spErr != nil && err == nil {
			err = spErr
		}
	}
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
			_ = c.kernel.Reload(cfg)
		}
	}
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return prof, nil
}

// RunDiag calls /sub/<token>/diag/ping against the bound panel.
func (c *Controller) RunDiag(ctx context.Context) v1.DiagResult {
	c.mu.Lock()
	base, tok := c.account.BaseURL, c.account.Token
	c.mu.Unlock()
	if tok == "" {
		return v1.DiagResult{OK: false, ErrorMessage: "no account bound"}
	}
	return c.subClient.PingDiag(ctx, sub.ParsedSubscription{BaseURL: base, Token: tok})
}
