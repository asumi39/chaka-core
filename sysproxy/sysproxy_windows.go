//go:build windows

package sysproxy

import (
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	internetSettingsKey    = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	optRefresh             = 37
	optSettingsChanged     = 39
	optPerConnectionOption = 75

	perConnFlags       = 1
	perConnProxyServer = 2
	perConnProxyBypass = 3

	proxyTypeDirect = 0x00000001
	proxyTypeProxy  = 0x00000002
)

// internetPerConnOption matches WinINet INTERNET_PER_CONN_OPTIONW on 64-bit Windows (16 bytes, Value at offset 8).
type internetPerConnOption struct {
	Option uint32
	Value  uint64
}

// internetPerConnOptionList matches WinINet INTERNET_PER_CONN_OPTION_LISTW on 64-bit Windows (32 bytes, Options at offset 24).
type internetPerConnOptionList struct {
	Size        uint32
	Connection  *uint16
	OptionCount uint32
	OptionError uint32
	Options     *internetPerConnOption
}

var (
	modWininet             = windows.NewLazySystemDLL("wininet.dll")
	procInternetSetOptionW = modWininet.NewProc("InternetSetOptionW")
)

// WindowsManager configures per-user WinINet proxy settings in both HKCU and
// Connections\DefaultConnectionSettings via INTERNET_OPTION_PER_CONNECTION_OPTION,
// broadcasting updates immediately to browsers, WinINet, and CEF desktop apps.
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
	server := fmt.Sprintf("%s:%d", host, port)
	override := buildProxyOverride(bypass)

	wininetErr := applyWininetPerConnection(true, server, override)
	if wininetErr != nil {
		k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKey, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return fmt.Errorf("sysproxy: WinINet (%v) and open Internet Settings key: %w", wininetErr, err)
		}
		defer k.Close()

		if err := k.SetDWordValue("ProxyEnable", 1); err != nil {
			return fmt.Errorf("sysproxy: set ProxyEnable: %w", err)
		}
		if err := k.SetStringValue("ProxyServer", server); err != nil {
			return fmt.Errorf("sysproxy: set ProxyServer: %w", err)
		}
		if override != "" {
			_ = k.SetStringValue("ProxyOverride", override)
		}
		notifyWininet()
	}

	w.touched = true
	w.lastHost = host
	w.lastPort = port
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
	// Clear whenever ProxyServer belongs to Chaka (even if ProxyEnable is already 0)
	// so ProxyServer, ProxyOverride, and DefaultConnectionSettings never stay stale,
	// while leaving unrelated proxies untouched.
	shouldClear := isMatchingProxyServer(server, wantServer) || (w.touched && enabled == 1 && strings.TrimSpace(server) == "")
	if shouldClear {
		_ = applyWininetPerConnection(false, "", "")
		if err := k.SetDWordValue("ProxyEnable", 0); err != nil {
			return fmt.Errorf("sysproxy: clear ProxyEnable: %w", err)
		}
		if err := k.DeleteValue("ProxyServer"); err != nil && !errors.Is(err, registry.ErrNotExist) {
			_ = k.SetStringValue("ProxyServer", "")
		}
		if err := k.DeleteValue("ProxyOverride"); err != nil && !errors.Is(err, registry.ErrNotExist) {
			_ = k.SetStringValue("ProxyOverride", "")
		}
		notifyWininet()
	}
	w.touched = false
	return nil
}

func isMatchingProxyServer(current, want string) bool {
	cur := strings.TrimSpace(current)
	target := strings.TrimSpace(want)
	if cur == "" || target == "" {
		return false
	}
	if strings.EqualFold(cur, target) {
		return true
	}
	if !strings.Contains(cur, "=") {
		return false
	}
	parts := strings.Split(cur, ";")
	matchedAny := false
	for _, p := range parts {
		entry := strings.TrimSpace(p)
		if entry == "" {
			continue
		}
		_, val, ok := strings.Cut(entry, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(val), target) {
			return false
		}
		matchedAny = true
	}
	return matchedAny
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
		if e1 == nil && e2 == nil && enabled == 1 && isMatchingProxyServer(server, want) {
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

func applyWininetPerConnection(enable bool, server, bypass string) error {
	var flags uint64 = proxyTypeDirect
	if enable {
		flags = proxyTypeDirect | proxyTypeProxy
	} else {
		server = ""
		bypass = ""
	}
	serverPtr, err := windows.UTF16PtrFromString(server)
	if err != nil {
		return err
	}
	bypassPtr, err := windows.UTF16PtrFromString(bypass)
	if err != nil {
		return err
	}
	options := []internetPerConnOption{
		{Option: perConnFlags, Value: flags},
		{Option: perConnProxyServer, Value: uint64(uintptr(unsafe.Pointer(serverPtr)))},
		{Option: perConnProxyBypass, Value: uint64(uintptr(unsafe.Pointer(bypassPtr)))},
	}
	list := internetPerConnOptionList{
		Connection:  nil,
		OptionCount: uint32(len(options)),
		OptionError: 0,
		Options:     &options[0],
	}
	list.Size = uint32(unsafe.Sizeof(list))

	r1, _, callErr := procInternetSetOptionW.Call(
		0,
		optPerConnectionOption,
		uintptr(unsafe.Pointer(&list)),
		uintptr(list.Size),
	)
	runtime.KeepAlive(serverPtr)
	runtime.KeepAlive(bypassPtr)
	runtime.KeepAlive(options)
	runtime.KeepAlive(&list)

	if r1 == 0 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return callErr
		}
		return fmt.Errorf("InternetSetOptionW(PER_CONNECTION_OPTION) failed")
	}
	notifyWininet()
	return nil
}

func notifyWininet() {
	_, _, _ = procInternetSetOptionW.Call(0, optSettingsChanged, 0, 0)
	_, _, _ = procInternetSetOptionW.Call(0, optRefresh, 0, 0)
}
