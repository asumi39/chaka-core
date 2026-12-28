//go:build windows

package sysproxy

import (
	"fmt"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	internetSettingsKey = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	optSettingsChanged  = 39
	optRefresh          = 37
)

var (
	modWininet             = windows.NewLazySystemDLL("wininet.dll")
	procInternetSetOptionW = modWininet.NewProc("InternetSetOptionW")
)

// WindowsManager configures per-user WinINet proxy settings in HKCU and
// broadcasts settings updates immediately to browsers and desktop apps.
type WindowsManager struct {
	mu       sync.Mutex
	touched  bool
	lastHost string
	lastPort int
}

// NewPlatformManager returns the Windows HKCU/WinINet system proxy manager.
func NewPlatformManager() Manager {
	return &WindowsManager{}
}

func (w *WindowsManager) Enable(host string, port int, bypass []string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.applyLocked(host, port, bypass)
}

func (w *WindowsManager) applyLocked(host string, port int, bypass []string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("sysproxy: open Internet Settings key: %w", err)
	}
	defer k.Close()

	server := fmt.Sprintf("%s:%d", host, port)
	if err := k.SetDWordValue("ProxyEnable", 1); err != nil {
		return fmt.Errorf("sysproxy: set ProxyEnable: %w", err)
	}
	if err := k.SetStringValue("ProxyServer", server); err != nil {
		return fmt.Errorf("sysproxy: set ProxyServer: %w", err)
	}
	override := buildProxyOverride(bypass)
	if override != "" {
		_ = k.SetStringValue("ProxyOverride", override)
	}
	w.touched = true
	w.lastHost = host
	w.lastPort = port
	notifyWininet()
	return nil
}

func (w *WindowsManager) Disable() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("sysproxy: open Internet Settings key: %w", err)
	}
	defer k.Close()

	host := w.lastHost
	if host == "" {
		host = "127.0.0.1"
	}
	port := w.lastPort
	if port <= 0 {
		port = DefaultMixedPort
	}
	wantServer := host + ":" + strconv.Itoa(port)

	enabled, _, _ := k.GetIntegerValue("ProxyEnable")
	server, _, _ := k.GetStringValue("ProxyServer")
	// Clear only when our own proxy entry is active so unrelated ports are untouched.
	if enabled == 1 && isMatchingProxyServer(server, wantServer) {
		if err := k.SetDWordValue("ProxyEnable", 0); err != nil {
			return fmt.Errorf("sysproxy: clear ProxyEnable: %w", err)
		}
		notifyWininet()
	}
	w.touched = false
	return nil
}

func isMatchingProxyServer(current, want string) bool {
	return strings.EqualFold(strings.TrimSpace(current), strings.TrimSpace(want))
}

func (w *WindowsManager) DisableServices(_ []string) error {
	return w.Disable()
}

func (w *WindowsManager) EnsureApplied(host string, port int, bypass []string) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.QUERY_VALUE)
	if err == nil {
		enabled, _, e1 := k.GetIntegerValue("ProxyEnable")
		server, _, e2 := k.GetStringValue("ProxyServer")
		_ = k.Close()
		want := fmt.Sprintf("%s:%d", host, port)
		if e1 == nil && e2 == nil && enabled == 1 && strings.EqualFold(strings.TrimSpace(server), want) {
			return false, nil
		}
	}
	return true, w.applyLocked(host, port, bypass)
}

func (w *WindowsManager) TouchedServices() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.touched {
		return nil
	}
	return []string{"wininet"}
}

func buildProxyOverride(bypass []string) string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(bypass)+1)
	add := func(s string) {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	for _, b := range bypass {
		add(b)
	}
	add("<local>")
	return strings.Join(out, ";")
}

func notifyWininet() {
	_, _, _ = procInternetSetOptionW.Call(0, optSettingsChanged, 0, 0)
	_, _, _ = procInternetSetOptionW.Call(0, optRefresh, 0, 0)
}
