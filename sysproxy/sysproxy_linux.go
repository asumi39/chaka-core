//go:build linux

package sysproxy

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

type linuxCmdRunner func(name string, args ...string) (string, error)
type linuxLookPath func(name string) (string, error)

// LinuxManager configures desktop system proxy settings on GNOME (gsettings)
// and KDE Plasma (kwriteconfig6/5 + D-Bus scheduler reload), degrading cleanly
// to a no-op on headless or unsupported Linux environments.
type LinuxManager struct {
	mu      sync.Mutex
	run     linuxCmdRunner
	look    linuxLookPath
	touched []string
	port    int
}

// NewPlatformManager returns a LinuxManager backed by host desktop tools.
func NewPlatformManager() Manager {
	return &LinuxManager{
		run:  defaultLinuxRunner,
		look: exec.LookPath,
		port: DefaultMixedPort,
	}
}

func defaultLinuxRunner(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

func (l *LinuxManager) Enable(host string, port int, bypass []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if port <= 0 {
		port = DefaultMixedPort
	}
	l.port = port

	var touched []string
	var firstErr error
	if _, err := l.look("gsettings"); err == nil {
		if err := l.enableGNOME(host, port, bypass); err != nil {
			firstErr = err
		} else {
			touched = append(touched, "gnome")
		}
	}
	if kw := l.kdeConfigTool(); kw != "" {
		if err := l.enableKDE(kw, host, port, bypass); err != nil && firstErr == nil {
			firstErr = err
		} else if err == nil {
			touched = append(touched, "kde")
		}
	}
	if len(touched) > 0 {
		l.touched = touched
	}
	return firstErr
}

func (l *LinuxManager) Disable() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.disableBackendsLocked(l.touched, true)
	l.touched = nil
	return err
}

func (l *LinuxManager) DisableServices(services []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.disableBackendsLocked(services, true)
	l.touched = nil
	return err
}

func (l *LinuxManager) TouchedServices() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.touched))
	copy(out, l.touched)
	return out
}

func (l *LinuxManager) EnsureApplied(host string, port int, bypass []string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.touched) == 0 {
		return false, nil
	}
	reapplied := false
	for _, be := range l.touched {
		switch be {
		case "gnome":
			mode, err := l.run("gsettings", "get", "org.gnome.system.proxy", "mode")
			if err == nil && strings.Trim(strings.TrimSpace(mode), "'\"") != "manual" {
				if err := l.enableGNOME(host, port, bypass); err != nil {
					return false, err
				}
				reapplied = true
			}
		case "kde":
			// KDE kioslaverc does not expose a lightweight uniform getter without kreadconfig; skip polling mutation.
		}
	}
	return reapplied, nil
}

func (l *LinuxManager) kdeConfigTool() string {
	for _, tool := range []string{"kwriteconfig6", "kwriteconfig5"} {
		if _, err := l.look(tool); err == nil {
			return tool
		}
	}
	return ""
}

func (l *LinuxManager) kdeReadTool() string {
	for _, tool := range []string{"kreadconfig6", "kreadconfig5"} {
		if _, err := l.look(tool); err == nil {
			return tool
		}
	}
	return ""
}

func (l *LinuxManager) enableGNOME(host string, port int, bypass []string) error {
	portStr := strconv.Itoa(port)
	cmds := [][]string{
		{"gsettings", "set", "org.gnome.system.proxy.http", "host", host},
		{"gsettings", "set", "org.gnome.system.proxy.http", "port", portStr},
		{"gsettings", "set", "org.gnome.system.proxy.https", "host", host},
		{"gsettings", "set", "org.gnome.system.proxy.https", "port", portStr},
		{"gsettings", "set", "org.gnome.system.proxy.socks", "host", host},
		{"gsettings", "set", "org.gnome.system.proxy.socks", "port", portStr},
		{"gsettings", "set", "org.gnome.system.proxy", "ignore-hosts", formatGSettingsList(bypass)},
		{"gsettings", "set", "org.gnome.system.proxy", "mode", "manual"},
	}
	for _, args := range cmds {
		if _, err := l.run(args[0], args[1:]...); err != nil {
			return fmt.Errorf("sysproxy(gnome): %s failed: %w", strings.Join(args, " "), err)
		}
	}
	return nil
}

func (l *LinuxManager) disableGNOME(checkUntracked bool) error {
	if _, err := l.look("gsettings"); err != nil {
		return nil
	}
	if checkUntracked {
		mode, err := l.run("gsettings", "get", "org.gnome.system.proxy", "mode")
		if err != nil || strings.Trim(strings.TrimSpace(mode), "'\"") != "manual" {
			return nil
		}
		host, _ := l.run("gsettings", "get", "org.gnome.system.proxy.http", "host")
		portOut, _ := l.run("gsettings", "get", "org.gnome.system.proxy.http", "port")
		if !isChakaLoopback(strings.Trim(strings.TrimSpace(host), "'\""), strings.TrimSpace(portOut), l.port) {
			return nil
		}
	}
	if _, err := l.run("gsettings", "set", "org.gnome.system.proxy", "mode", "none"); err != nil {
		return fmt.Errorf("sysproxy(gnome): disable failed: %w", err)
	}
	return nil
}

func (l *LinuxManager) enableKDE(kw, host string, port int, bypass []string) error {
	addr := fmt.Sprintf("http://%s:%d", host, port)
	socks := fmt.Sprintf("socks://%s:%d", host, port)
	noProxy := strings.Join(bypass, ",")
	cmds := [][]string{
		{kw, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType", "1"},
		{kw, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "httpProxy", addr},
		{kw, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "httpsProxy", addr},
		{kw, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "socksProxy", socks},
		{kw, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "NoProxyFor", noProxy},
	}
	for _, args := range cmds {
		if _, err := l.run(args[0], args[1:]...); err != nil {
			return fmt.Errorf("sysproxy(kde): %s failed: %w", strings.Join(args, " "), err)
		}
	}
	l.notifyKDEReparse()
	return nil
}

func (l *LinuxManager) disableKDE(checkUntracked bool) error {
	kw := l.kdeConfigTool()
	if kw == "" {
		return nil
	}
	if checkUntracked {
		kr := l.kdeReadTool()
		if kr == "" {
			return nil
		}
		ptype, err := l.run(kr, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType")
		if err != nil || strings.TrimSpace(ptype) != "1" {
			return nil
		}
		httpProxy, _ := l.run(kr, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "httpProxy")
		if !isChakaProxyURL(strings.TrimSpace(httpProxy), l.port) {
			return nil
		}
	}
	if _, err := l.run(kw, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", "ProxyType", "0"); err != nil {
		return fmt.Errorf("sysproxy(kde): disable failed: %w", err)
	}
	l.notifyKDEReparse()
	return nil
}

func (l *LinuxManager) notifyKDEReparse() {
	if _, err := l.look("dbus-send"); err != nil {
		return
	}
	_, _ = l.run("dbus-send", "--type=signal", "/KIO/Scheduler", "org.kde.KIO.Scheduler.reparseConfiguration", "string:")
}

func (l *LinuxManager) disableBackendsLocked(services []string, sweepUntracked bool) error {
	seen := map[string]bool{}
	var firstErr error
	for _, s := range services {
		key := strings.ToLower(strings.TrimSpace(s))
		if seen[key] {
			continue
		}
		seen[key] = true
		var err error
		switch key {
		case "gnome":
			err = l.disableGNOME(false)
		case "kde":
			err = l.disableKDE(false)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if sweepUntracked {
		if !seen["gnome"] {
			if err := l.disableGNOME(true); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if !seen["kde"] {
			if err := l.disableKDE(true); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func formatGSettingsList(items []string) string {
	quoted := make([]string, 0, len(items))
	for _, item := range items {
		escaped := strings.ReplaceAll(item, "'", "\\'")
		quoted = append(quoted, "'"+escaped+"'")
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func isChakaLoopback(host, portStr string, expectedPort int) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h != "127.0.0.1" && h != "localhost" {
		return false
	}
	p, err := strconv.Atoi(strings.TrimSpace(portStr))
	return err == nil && p == expectedPort
}

func isChakaProxyURL(raw string, expectedPort int) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "http://"), "https://")
	return s == fmt.Sprintf("127.0.0.1:%d", expectedPort) || s == fmt.Sprintf("localhost:%d", expectedPort)
}
