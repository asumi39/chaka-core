//go:build darwin

package sysproxy

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// CommandRunner abstracts `networksetup` execution for unit testing.
type CommandRunner interface {
	Run(name string, args ...string) ([]byte, error)
}

type osRunner struct{}

func (osRunner) Run(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// DarwinManager configures macOS Wi-Fi/Ethernet system proxies via `networksetup`.
type DarwinManager struct {
	mu      sync.Mutex
	runner  CommandRunner
	touched []string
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

	if len(d.touched) == 0 {
		return nil
	}
	var firstErr error
	for _, svc := range d.touched {
		for _, flag := range []string{"-setwebproxystate", "-setsecurewebproxystate", "-setsocksfirewallproxystate"} {
			if out, err := d.runner.Run("networksetup", flag, svc, "off"); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("networksetup %s %s off: %w (%s)", flag, svc, err, strings.TrimSpace(string(out)))
			}
		}
	}
	d.touched = nil
	return firstErr
}

func (d *DarwinManager) markTouchedLocked(svc string) {
	for _, existing := range d.touched {
		if existing == svc {
			return
		}
	}
	d.touched = append(d.touched, svc)
}

func (d *DarwinManager) activeServices() ([]string, error) {
	out, err := d.runner.Run("networksetup", "-listallnetworkservices")
	if err != nil {
		return nil, fmt.Errorf("sysproxy: list network services: %w", err)
	}
	var candidates []string
	var fallback []string
	for i, raw := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || i == 0 && strings.HasPrefix(line, "An asterisk") {
			continue
		}
		if strings.HasPrefix(line, "*") {
			continue
		}
		fallback = append(fallback, line)
		if isPrimaryService(line) {
			candidates = append(candidates, line)
		}
	}
	if len(candidates) == 0 {
		candidates = fallback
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
