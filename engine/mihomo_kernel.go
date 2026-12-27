//go:build with_gvisor

package engine

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/metacubex/mihomo/adapter"
	"github.com/metacubex/mihomo/adapter/outboundgroup"
	"github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/hub"
	"github.com/metacubex/mihomo/hub/executor"
	"github.com/metacubex/mihomo/tunnel"
)

// MihomoVersion identifies the pinned embedded MetaCubeX/mihomo core.
const MihomoVersion = "v1.19.36"

// MihomoKernel embeds MetaCubeX/mihomo directly with gVisor TUN and native
// type: tailscale + ts:// MagicDNS support (requires build tag `with_gvisor`).
type MihomoKernel struct {
	mu      sync.Mutex
	homeDir string
	running bool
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

func (m *MihomoKernel) Mode() string     { return "mihomo/" + MihomoVersion }
func (m *MihomoKernel) Privileged() bool { return os.Geteuid() == 0 }

func (m *MihomoKernel) Start(cfgYAML []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg, err := executor.ParseWithBytes(cfgYAML)
	if err != nil {
		return fmt.Errorf("mihomo: parse config: %w", err)
	}
	hub.ApplyConfig(cfg)
	m.running = true
	return nil
}

func (m *MihomoKernel) Reload(cfgYAML []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return nil
	}
	cfg, err := executor.ParseWithBytes(cfgYAML)
	if err != nil {
		return fmt.Errorf("mihomo: parse reload config: %w", err)
	}
	hub.ApplyConfig(cfg)
	return nil
}

func (m *MihomoKernel) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.running {
		return nil
	}
	executor.Shutdown()
	m.running = false
	return nil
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
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	delay, err := p.URLTest(ctx, url, nil)
	if err != nil {
		return 0, err
	}
	return int(delay), nil
}
