package engine

import (
	"context"
	"sync"
	"time"

	"github.com/asumi39/chaka-core/kernelrpc"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

const helperStatusCacheTTL = 2 * time.Second

type tunTargetSetter interface {
	SetTargetTUN(useTUN bool)
}

type helperStatusProvider interface {
	HelperStatus() *v1.HelperInfo
}

func setKernelTUNTarget(k Kernel, useTUN bool) {
	if setter, ok := k.(tunTargetSetter); ok {
		setter.SetTargetTUN(useTUN)
	}
}

func kernelHelperStatus(k Kernel) *v1.HelperInfo {
	if provider, ok := k.(helperStatusProvider); ok {
		return provider.HelperStatus()
	}
	return nil
}

// HybridKernel transparently routes System Proxy mode to an in-process local
// Kernel and TUN mode to a decoupled privileged kernelrpc helper daemon,
// enforcing strict mutual exclusion so only one mihomo instance runs at a time.
type HybridKernel struct {
	local            Kernel
	remote           *kernelrpc.Client
	expectedSHA256   string
	legacySocketPath string

	mu            sync.Mutex
	targetTUN     bool
	activeBackend string // "" | "local" | "remote"
	cachedHelper  *v1.HelperInfo
	cachedAt      time.Time
}

// NewHybridKernel builds a HybridKernel combining local and remote kernelrpc backends.
func NewHybridKernel(local Kernel, helperSocketPath, legacySocketPath, expectedSHA256 string) *HybridKernel {
	return &HybridKernel{
		local:            local,
		remote:           kernelrpc.NewClient(helperSocketPath, MihomoVersion),
		expectedSHA256:   expectedSHA256,
		legacySocketPath: legacySocketPath,
	}
}

func (h *HybridKernel) SetTargetTUN(useTUN bool) {
	h.mu.Lock()
	h.targetTUN = useTUN
	h.mu.Unlock()
}

// SetDataDir configures the user data directory propagated to the remote kernel helper.
func (h *HybridKernel) SetDataDir(dir string) {
	if h.remote != nil {
		h.remote.SetDataDir(dir)
	}
}

func (h *HybridKernel) invalidateCacheLocked() {
	h.cachedHelper = nil
	h.cachedAt = time.Time{}
}

func (h *HybridKernel) Mode() string {
	h.mu.Lock()
	active := h.activeBackend
	h.mu.Unlock()
	if active == "remote" {
		return h.remote.Mode()
	}
	return h.local.Mode()
}

func (h *HybridKernel) Privileged() bool {
	info := h.HelperStatus()
	if info == nil {
		return false
	}
	return info.Status == v1.HelperReady || info.Status == v1.HelperOutdated
}

// HelperStatus probes the decoupled privileged kernel helper (cached for 2s)
// and detects legacy monolithic /var/run/chaka.sock installations.
func (h *HybridKernel) HelperStatus() *v1.HelperInfo {
	h.mu.Lock()
	if h.cachedHelper != nil && time.Since(h.cachedAt) < helperStatusCacheTTL {
		cp := *h.cachedHelper
		h.mu.Unlock()
		return &cp
	}
	h.mu.Unlock()

	computed := h.probeHelperStatus()

	h.mu.Lock()
	cp := *computed
	h.cachedHelper = &cp
	h.cachedAt = time.Now()
	h.mu.Unlock()
	return computed
}

func (h *HybridKernel) probeHelperStatus() *v1.HelperInfo {
	status := &v1.HelperInfo{
		Status:         v1.HelperNotInstalled,
		Installed:      false,
		UpToDate:       false,
		ExpectedMihomo: MihomoVersion,
		ExpectedSHA256: h.expectedSHA256,
	}

	if h.remote != nil && h.remote.SocketPath() != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		info, err := h.remote.HelperInfo(ctx)
		cancel()
		if err == nil && info.Privileged {
			status.Installed = true
			status.HelperVersion = info.HelperVersion
			status.MihomoVersion = info.MihomoVersion
			status.BinarySHA256 = info.BinarySHA256
			if info.ProtocolVersion != kernelrpc.ProtocolVersion {
				status.Status = v1.HelperIncompatible
				status.UpToDate = false
			} else if info.MihomoVersion != MihomoVersion || info.HelperVersion != kernelrpc.HelperVersion {
				// Staleness is decided by explicit semantic versions only. The whole-binary
				// hash changes on any control-plane edit and must never trigger a root upgrade.
				status.Status = v1.HelperOutdated
				status.UpToDate = false
			} else {
				status.Status = v1.HelperReady
				status.UpToDate = true
			}
			return status
		}
	}

	if h.legacySocketPath != "" && kernelrpc.ProbeAddress(h.legacySocketPath, 200*time.Millisecond) {
		status.Status = v1.HelperLegacy
		status.Installed = true
		status.UpToDate = false
		status.LegacyDetected = true
		return status
	}

	return status
}

func (h *HybridKernel) Validate(cfgYAML []byte) error {
	h.mu.Lock()
	useTUN := h.targetTUN
	h.mu.Unlock()
	if useTUN && h.Privileged() {
		if err := h.remote.Validate(cfgYAML); err == nil {
			return nil
		} else {
			h.mu.Lock()
			h.invalidateCacheLocked()
			h.mu.Unlock()
			return err
		}
	}
	return h.local.Validate(cfgYAML)
}

func (h *HybridKernel) Start(cfgYAML []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invalidateCacheLocked()

	if h.targetTUN {
		if h.activeBackend == "local" {
			_ = h.local.Stop()
			h.activeBackend = ""
		}
		if err := h.remote.Start(cfgYAML); err != nil {
			return err
		}
		h.activeBackend = "remote"
		return nil
	}

	// Ensure no stale privileged mihomo process holds mixed-port/controller.
	h.stopRemoteIfNeededLocked(h.activeBackend == "remote")
	if err := h.local.Start(cfgYAML); err != nil {
		return err
	}
	h.activeBackend = "local"
	return nil
}

func (h *HybridKernel) Reload(cfgYAML []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.invalidateCacheLocked()

	if h.targetTUN {
		if h.activeBackend == "remote" {
			return h.remote.Reload(cfgYAML)
		}
		if h.activeBackend == "local" {
			_ = h.local.Stop()
			h.activeBackend = ""
		}
		if err := h.remote.Start(cfgYAML); err != nil {
			return err
		}
		h.activeBackend = "remote"
		return nil
	}

	if h.activeBackend == "local" {
		return h.local.Reload(cfgYAML)
	}
	h.stopRemoteIfNeededLocked(h.activeBackend == "remote")
	if err := h.local.Start(cfgYAML); err != nil {
		return err
	}
	h.activeBackend = "local"
	return nil
}

func (h *HybridKernel) StopStaleRemote() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopRemoteIfNeededLocked(false)
}

func (h *HybridKernel) stopRemoteIfNeededLocked(knownActive bool) {
	if h.remote == nil || h.remote.SocketPath() == "" {
		return
	}
	if knownActive {
		_ = h.remote.Stop()
		h.activeBackend = ""
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	info, err := h.remote.HelperInfo(ctx)
	cancel()
	if err == nil && info.Running {
		_ = h.remote.Stop()
	}
}

func (h *HybridKernel) Stop() error {
	h.mu.Lock()
	active := h.activeBackend
	h.activeBackend = ""
	h.invalidateCacheLocked()
	h.mu.Unlock()

	var localErr, remoteErr error
	if active == "local" || active == "" {
		localErr = h.local.Stop()
	}
	if active == "remote" {
		remoteErr = h.remote.Stop()
	} else if h.remote != nil && h.remote.SocketPath() != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
		info, err := h.remote.HelperInfo(ctx)
		cancel()
		if err == nil && info.Running {
			remoteErr = h.remote.Stop()
		}
	}
	if remoteErr != nil {
		return remoteErr
	}
	return localErr
}

func (h *HybridKernel) SetModeFast(mode string) error {
	h.mu.Lock()
	active := h.activeBackend
	h.mu.Unlock()
	if active == "remote" {
		return h.remote.SetModeFast(mode)
	}
	return h.local.SetModeFast(mode)
}

func (h *HybridKernel) SelectProxy(group, name string) error {
	h.mu.Lock()
	active := h.activeBackend
	h.mu.Unlock()
	if active == "remote" {
		return h.remote.SelectProxy(group, name)
	}
	return h.local.SelectProxy(group, name)
}

func (h *HybridKernel) CloseAllConnections() int {
	h.mu.Lock()
	active := h.activeBackend
	h.mu.Unlock()
	if active == "remote" {
		return h.remote.CloseAllConnections()
	}
	return h.local.CloseAllConnections()
}

func (h *HybridKernel) FlushDNS() {
	h.mu.Lock()
	active := h.activeBackend
	h.mu.Unlock()
	if active == "remote" {
		h.remote.FlushDNS()
		return
	}
	h.local.FlushDNS()
}

func (h *HybridKernel) Delay(name, url string) (int, error) {
	h.mu.Lock()
	active := h.activeBackend
	h.mu.Unlock()
	if active == "remote" {
		return h.remote.Delay(name, url)
	}
	return h.local.Delay(name, url)
}

// PullRemoteLogs fetches helper logs since afterSeq with a short timeout.
func (h *HybridKernel) PullRemoteLogs(afterSeq uint64, limit int) ([]kernelrpc.LogEntry, uint64, error) {
	if h.remote == nil || h.remote.SocketPath() == "" {
		return nil, afterSeq, nil
	}
	res, err := pullRemoteWithTimeout(h.remote, afterSeq, limit)
	if err != nil {
		return nil, afterSeq, err
	}
	return res.Entries, res.NextSeq, nil
}

// SetRemoteLogLevel forwards log-level changes to the privileged helper on a best-effort basis.
func (h *HybridKernel) SetRemoteLogLevel(level string) {
	if h.remote == nil || h.remote.SocketPath() == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	_ = h.remote.SetLogLevel(ctx, level)
}
