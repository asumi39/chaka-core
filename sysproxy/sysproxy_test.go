//go:build darwin

package sysproxy

import (
	"slices"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls   []string
	proxyOn bool
	server  string
	port    string
}

func (f *fakeRunner) Run(name string, args ...string) ([]byte, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, cmd)
	if len(args) == 1 && args[0] == "-listallnetworkservices" {
		return []byte("An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n*Bluetooth PAN\nUSB 10/100/1000 LAN\n"), nil
	}
	if len(args) == 2 && args[0] == "-getinfo" {
		if args[1] == "Wi-Fi" {
			return []byte("DHCP Configuration\nIP address: 192.168.1.42\n"), nil
		}
		return []byte("DHCP Configuration\nIP address: none\n"), nil
	}
	if len(args) == 2 && (args[0] == "-getwebproxy" || args[0] == "-getsecurewebproxy" || args[0] == "-getsocksfirewallproxy") {
		if f.proxyOn && args[1] == "Wi-Fi" {
			srv := f.server
			if srv == "" {
				srv = "127.0.0.1"
			}
			pt := f.port
			if pt == "" {
				pt = "7893"
			}
			return []byte("Enabled: Yes\nServer: " + srv + "\nPort: " + pt + "\n"), nil
		}
		return []byte("Enabled: No\nServer: \nPort: 0\n"), nil
	}
	return nil, nil
}

func TestDarwinManagerEnableDisable(t *testing.T) {
	fr := &fakeRunner{}
	mgr := NewDarwinManager(fr)

	bypass := DefaultBypassDomains(true)
	if err := mgr.Enable("127.0.0.1", 7893, bypass); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}

	wantEnable := []string{
		"networksetup -setwebproxy Wi-Fi 127.0.0.1 7893",
		"networksetup -setsecurewebproxy Wi-Fi 127.0.0.1 7893",
		"networksetup -setsocksfirewallproxy Wi-Fi 127.0.0.1 7893",
	}
	for _, want := range wantEnable {
		if !slices.Contains(fr.calls, want) {
			t.Fatalf("missing call %q in %v", want, fr.calls)
		}
	}
	if !slices.Equal(mgr.TouchedServices(), []string{"Wi-Fi"}) {
		t.Fatalf("expected TouchedServices=[Wi-Fi], got %v", mgr.TouchedServices())
	}

	for _, c := range fr.calls {
		if strings.Contains(c, "Bluetooth PAN") || strings.Contains(c, "USB 10/100/1000 LAN") && strings.Contains(c, "setwebproxy") {
			t.Fatalf("should not configure inactive/disabled service: %s", c)
		}
	}
	hasBypass := false
	for _, c := range fr.calls {
		if strings.Contains(c, "-setproxybypassdomains Wi-Fi") && strings.Contains(c, "100.64.0.0/10") && strings.Contains(c, "*.ts.net") {
			hasBypass = true
		}
	}
	if !hasBypass {
		t.Fatalf("expected system Tailscale bypass domains in %v", fr.calls)
	}

	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	if !slices.Contains(fr.calls, "networksetup -setwebproxystate Wi-Fi off") ||
		!slices.Contains(fr.calls, "networksetup -setsecurewebproxystate Wi-Fi off") ||
		!slices.Contains(fr.calls, "networksetup -setsocksfirewallproxystate Wi-Fi off") {
		t.Fatalf("expected all three proxy states turned off, got %v", fr.calls)
	}

	// Idempotent second disable performs no proxy-state writes.
	before := len(fr.calls)
	if err := mgr.Disable(); err != nil {
		t.Fatalf("second Disable failed: %v", err)
	}
	for _, c := range fr.calls[before:] {
		if strings.Contains(c, "-setwebproxystate") ||
			strings.Contains(c, "-setsecurewebproxystate") ||
			strings.Contains(c, "-setsocksfirewallproxystate") {
			t.Fatalf("expected idempotent second disable to perform no state writes, got %s", c)
		}
	}
}

func TestDarwinManagerDisableClearsUntrackedMatchingPortOnly(t *testing.T) {
	// Untracked active service on Chaka's port (7893) must be disabled even when touched is empty.
	frChaka := &fakeRunner{proxyOn: true, server: "127.0.0.1", port: "7893"}
	mgrChaka := NewDarwinManager(frChaka)
	if err := mgrChaka.Disable(); err != nil {
		t.Fatalf("Disable on untracked 7893 failed: %v", err)
	}
	if !slices.Contains(frChaka.calls, "networksetup -setwebproxystate Wi-Fi off") ||
		!slices.Contains(frChaka.calls, "networksetup -setsecurewebproxystate Wi-Fi off") ||
		!slices.Contains(frChaka.calls, "networksetup -setsocksfirewallproxystate Wi-Fi off") {
		t.Fatalf("expected untracked 127.0.0.1:7893 service disabled, got %v", frChaka.calls)
	}

	// Active service on another port (7890) must be left untouched.
	frOther := &fakeRunner{proxyOn: true, server: "127.0.0.1", port: "7890"}
	mgrOther := NewDarwinManager(frOther)
	if err := mgrOther.Disable(); err != nil {
		t.Fatalf("Disable with foreign 7890 failed: %v", err)
	}
	for _, c := range frOther.calls {
		if strings.Contains(c, "proxystate") {
			t.Fatalf("should not disable unrelated port 7890 proxy: %s", c)
		}
	}
}

func TestDarwinManagerCrashCleanupAndProxyGuard(t *testing.T) {
	fr := &fakeRunner{proxyOn: true, server: "127.0.0.1", port: "7893"}
	mgr := NewDarwinManager(fr)

	// Crash cleanup clears both persisted services and active localhost services.
	if err := mgr.DisableServices([]string{"Ethernet"}); err != nil {
		t.Fatalf("DisableServices failed: %v", err)
	}
	if !slices.Contains(fr.calls, "networksetup -setwebproxystate Ethernet off") ||
		!slices.Contains(fr.calls, "networksetup -setwebproxystate Wi-Fi off") {
		t.Fatalf("expected both Ethernet and Wi-Fi cleaned up, got %v", fr.calls)
	}

	// Proxy Guard does not re-apply when already matching.
	fr.calls = nil
	reapplied, err := mgr.EnsureApplied("127.0.0.1", 7893, DefaultBypassDomains(false))
	if err != nil || reapplied {
		t.Fatalf("expected no reapply when matching, got reapplied=%v err=%v", reapplied, err)
	}

	// Proxy Guard re-applies when macOS drifted/cleared proxy after SSID change.
	fr.proxyOn = false
	fr.calls = nil
	reapplied, err = mgr.EnsureApplied("127.0.0.1", 7893, DefaultBypassDomains(false))
	if err != nil || !reapplied {
		t.Fatalf("expected reapply after drift, got reapplied=%v err=%v", reapplied, err)
	}
	if !slices.Contains(fr.calls, "networksetup -setwebproxy Wi-Fi 127.0.0.1 7893") {
		t.Fatalf("expected proxy re-enabled on Wi-Fi, got %v", fr.calls)
	}
}
