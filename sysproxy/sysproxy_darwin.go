//go:build darwin

package sysproxy

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const networkSetupTimeout = 5 * time.Second

// CommandRunner abstracts `networksetup` execution for unit testing.
type CommandRunner interface {
	Run(name string, args ...string) ([]byte, error)
}

type osRunner struct{}

func (osRunner) Run(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), networkSetupTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// DarwinManager configures macOS Wi-Fi/Ethernet system proxies via `networksetup`
// with per-command timeouts, crash cleanup, and Proxy Guard drift detection.
type DarwinManager struct {
	mu       sync.Mutex
	runner   CommandRunner
	touched  []string
	lastPort int
}

// NewPlatformManager returns a macOS system proxy manager backed by `networksetup`.
func NewPlatformManager() Manager {
	return NewDarwinManager(nil)
}

// NewDarwinManager constructs a DarwinManager with an optional test CommandRunner.
func NewDarwinManager(runner CommandRunner) *DarwinManager {
	if runner == nil {
		runner = osRunner{}
	}
	return &DarwinManager{runner: runner}
}

func (d *DarwinManager) Enable(host string, port int, bypass []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	services, err := d.activeServices()
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return fmt.Errorf("sysproxy: no active macOS network services found")
	}
	return d.applyToServicesLocked(services, host, port, bypass)
}

func (d *DarwinManager) applyToServicesLocked(services []string, host string, port int, bypass []string) error {
	d.lastPort = port
	portStr := strconv.Itoa(port)
	var firstErr error
	for _, svc := range services {
		cmds := [][]string{
			{"-setwebproxy", svc, host, portStr},
			{"-setwebproxystate", svc, "on"},
			{"-setsecurewebproxy", svc, host, portStr},
			{"-setsecurewebproxystate", svc, "on"},
			{"-setsocksfirewallproxy", svc, host, portStr},
			{"-setsocksfirewallproxystate", svc, "on"},
		}
		if len(bypass) > 0 {
			bp := append([]string{"-setproxybypassdomains", svc}, bypass...)
			cmds = append(cmds, bp)
		}
		for _, args := range cmds {
			if out, err := d.runner.Run("networksetup", args...); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("networksetup %v: %w (%s)", args, err, strings.TrimSpace(string(out)))
			}
		}
		d.markTouchedLocked(svc)
	}
	return firstErr
}

func (d *DarwinManager) Disable() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	port := d.lastPort
	if port <= 0 {
		port = DefaultMixedPort
	}
	portStr := strconv.Itoa(port)

	targetSet := make(map[string]struct{}, len(d.touched))
	var targets []string
	add := func(svc string) {
		s := strings.TrimSpace(svc)
		if s == "" {
			return
		}
		if _, exists := targetSet[s]; exists {
			return
		}
		targetSet[s] = struct{}{}
		targets = append(targets, s)
	}
	for _, svc := range d.touched {
		add(svc)
	}
	if enabled, err := d.listEnabledServices(); err == nil {
		for _, svc := range enabled {
			if d.proxyMatches(svc, "-getwebproxy", "127.0.0.1", portStr) ||
				d.proxyMatches(svc, "-getsecurewebproxy", "127.0.0.1", portStr) ||
				d.proxyMatches(svc, "-getsocksfirewallproxy", "127.0.0.1", portStr) {
				add(svc)
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	err := d.disableListLocked(targets)
	d.touched = nil
	return err
}

// TouchedServices returns a copy of network services modified by this manager.
func (d *DarwinManager) TouchedServices() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.touched)
}

// DisableServices cleans up persisted dirty services and any enabled service still
// pointing at Chaka's loopback port after an unclean shutdown.
func (d *DarwinManager) DisableServices(services []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	port := d.lastPort
	if port <= 0 {
		port = DefaultMixedPort
	}
	portStr := strconv.Itoa(port)

	targetSet := make(map[string]struct{}, len(services)+len(d.touched))
	var targets []string
	add := func(svc string) {
		s := strings.TrimSpace(svc)
		if s == "" {
			return
		}
		if _, exists := targetSet[s]; exists {
			return
		}
		targetSet[s] = struct{}{}
		targets = append(targets, s)
	}

	for _, svc := range services {
		add(svc)
	}
	for _, svc := range d.touched {
		add(svc)
	}
	if enabled, err := d.listEnabledServices(); err == nil {
		for _, svc := range enabled {
			if d.proxyMatches(svc, "-getwebproxy", "127.0.0.1", portStr) ||
				d.proxyMatches(svc, "-getsecurewebproxy", "127.0.0.1", portStr) ||
				d.proxyMatches(svc, "-getsocksfirewallproxy", "127.0.0.1", portStr) {
				add(svc)
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}
	err := d.disableListLocked(targets)
	d.touched = nil
	return err
}

// EnsureApplied checks active services and re-applies system proxy settings only
// if macOS cleared or changed them (e.g., after Wi-Fi/SSID switching or wake).
func (d *DarwinManager) EnsureApplied(host string, port int, bypass []string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	services, err := d.activeServices()
	if err != nil {
		return false, err
	}
	if len(services) == 0 {
		return false, nil
	}

	portStr := strconv.Itoa(port)
	var drifted []string
	for _, svc := range services {
		webOK := d.proxyMatches(svc, "-getwebproxy", host, portStr)
		secOK := d.proxyMatches(svc, "-getsecurewebproxy", host, portStr)
		socksOK := d.proxyMatches(svc, "-getsocksfirewallproxy", host, portStr)
		if !webOK || !secOK || !socksOK {
			drifted = append(drifted, svc)
		}
	}
	if len(drifted) == 0 {
		return false, nil
	}
	return true, d.applyToServicesLocked(drifted, host, port, bypass)
}

func (d *DarwinManager) disableListLocked(services []string) error {
	var firstErr error
	for _, svc := range services {
		for _, flag := range []string{"-setwebproxystate", "-setsecurewebproxystate", "-setsocksfirewallproxystate"} {
			if out, err := d.runner.Run("networksetup", flag, svc, "off"); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("networksetup %s %s off: %w (%s)", flag, svc, err, strings.TrimSpace(string(out)))
			}
		}
		if out, err := d.runner.Run("networksetup", "-setproxybypassdomains", svc, "Empty"); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("networksetup -setproxybypassdomains %s Empty: %w (%s)", svc, err, strings.TrimSpace(string(out)))
		}
	}
	return firstErr
}

func (d *DarwinManager) proxyMatches(svc, flag, wantHost, wantPort string) bool {
	out, err := d.runner.Run("networksetup", flag, svc)
	if err != nil {
		return false
	}
	enabled, server, port := parseProxyOutput(string(out))
	return enabled && server == wantHost && port == wantPort
}

func parseProxyOutput(text string) (enabled bool, server, port string) {
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "Enabled:") {
			val := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "Enabled:")))
			enabled = (val == "yes")
		} else if strings.HasPrefix(line, "Server:") {
			server = strings.TrimSpace(strings.TrimPrefix(line, "Server:"))
		} else if strings.HasPrefix(line, "Port:") {
			port = strings.TrimSpace(strings.TrimPrefix(line, "Port:"))
		}
	}
	return enabled, server, port
}

func (d *DarwinManager) markTouchedLocked(svc string) {
	for _, existing := range d.touched {
		if existing == svc {
			return
		}
	}
	d.touched = append(d.touched, svc)
}

func (d *DarwinManager) listEnabledServices() ([]string, error) {
	out, err := d.runner.Run("networksetup", "-listallnetworkservices")
	if err != nil {
		return nil, fmt.Errorf("sysproxy: list network services: %w", err)
	}
	var services []string
	for i, raw := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || i == 0 && strings.HasPrefix(line, "An asterisk") {
			continue
		}
		if strings.HasPrefix(line, "*") {
			continue
		}
		services = append(services, line)
	}
	return services, nil
}

func (d *DarwinManager) activeServices() ([]string, error) {
	enabled, err := d.listEnabledServices()
	if err != nil {
		return nil, err
	}
	var candidates []string
	for _, line := range enabled {
		if isPrimaryService(line) {
			candidates = append(candidates, line)
		}
	}
	if len(candidates) == 0 {
		candidates = enabled
	}

	var active []string
	for _, svc := range candidates {
		info, err := d.runner.Run("networksetup", "-getinfo", svc)
		if err != nil {
			continue
		}
		if hasIPv4Address(string(info)) {
			active = append(active, svc)
		}
	}
	return active, nil
}

func isPrimaryService(name string) bool {
	lower := strings.ToLower(name)
	for _, kw := range []string{"wi-fi", "wifi", "ethernet", "usb", "thunderbolt"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func hasIPv4Address(info string) bool {
	for _, raw := range strings.Split(info, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "IP address:") {
			val := strings.TrimSpace(strings.TrimPrefix(line, "IP address:"))
			if val != "" && val != "none" {
				return true
			}
		}
	}
	return false
}
