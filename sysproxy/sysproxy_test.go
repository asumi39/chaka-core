//go:build darwin

package sysproxy

import (
	"slices"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls          []string
	proxyOn        bool
	proxyOnService string
	proxyFlagOnly  string
	server         string
	port           string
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
		targetSvc := f.proxyOnService
		if targetSvc == "" {
			targetSvc = "Wi-Fi"
		}
		flagMatch := f.proxyFlagOnly == "" || args[0] == f.proxyFlagOnly
		if f.proxyOn && args[1] == targetSvc && flagMatch {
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
	for _, want := range []string{
		"networksetup -setwebproxystate Wi-Fi off",
		"networksetup -setsecurewebproxystate Wi-Fi off",
		"networksetup -setsocksfirewallproxystate Wi-Fi off",
		"networksetup -setproxybypassdomains Wi-Fi Empty",
	} {
		if !slices.Contains(fr.calls, want) {
			t.Fatalf("expected %q in %v", want, fr.calls)
		}
	}

	// Idempotent second disable performs no proxy-state writes.
	before := len(fr.calls)
	if err := mgr.Disable(); err != nil {
		t.Fatalf("second Disable failed: %v", err)
	}
	for _, c := range fr.calls[before:] {
		if strings.Contains(c, "-setwebproxystate") ||
			strings.Contains(c, "-setsecurewebproxystate") ||
			strings.Contains(c, "-setsocksfirewallproxystate") ||
			strings.Contains(c, "-setproxybypassdomains") {
			t.Fatalf("expected idempotent second disable to perform no state writes, got %s", c)
		}
	}
}

func TestDarwinManagerDisableClearsDisconnectedAndMatchingPortOnly(t *testing.T) {
	// Disconnected service (IP address: none) with leftover Chaka port (7893) must be cleared.
	frDisc := &fakeRunner{proxyOn: true, proxyOnService: "USB 10/100/1000 LAN", server: "127.0.0.1", port: "7893"}
	mgrDisc := NewDarwinManager(frDisc)
	if err := mgrDisc.Disable(); err != nil {
		t.Fatalf("Disable on disconnected 7893 failed: %v", err)
	}
	for _, want := range []string{
		"networksetup -setwebproxystate USB 10/100/1000 LAN off",
		"networksetup -setsecurewebproxystate USB 10/100/1000 LAN off",
		"networksetup -setsocksfirewallproxystate USB 10/100/1000 LAN off",
		"networksetup -setproxybypassdomains USB 10/100/1000 LAN Empty",
	} {
		if !slices.Contains(frDisc.calls, want) {
			t.Fatalf("expected %q in %v", want, frDisc.calls)
		}
	}

	// Active service on another port (7890) must be left untouched.
	frOther := &fakeRunner{proxyOn: true, server: "127.0.0.1", port: "7890"}
	mgrOther := NewDarwinManager(frOther)
	if err := mgrOther.Disable(); err != nil {
		t.Fatalf("Disable with foreign 7890 failed: %v", err)
	}
	for _, c := range frOther.calls {
		if strings.Contains(c, "proxystate") || strings.Contains(c, "bypassdomains") {
			t.Fatalf("should not disable unrelated port 7890 proxy: %s", c)
		}
	}
}

func TestDarwinManagerCrashCleanupAndProxyGuard(t *testing.T) {
	// Crash cleanup checks -getsecurewebproxy too and clears matching port services.
	fr := &fakeRunner{proxyOn: true, proxyFlagOnly: "-getsecurewebproxy", server: "127.0.0.1", port: "7893"}
	mgr := NewDarwinManager(fr)
	if err := mgr.DisableServices([]string{"Ethernet"}); err != nil {
		t.Fatalf("DisableServices failed: %v", err)
	}
	for _, want := range []string{
		"networksetup -setwebproxystate Ethernet off",
		"networksetup -setproxybypassdomains Ethernet Empty",
		"networksetup -setwebproxystate Wi-Fi off",
		"networksetup -setproxybypassdomains Wi-Fi Empty",
	} {
		if !slices.Contains(fr.calls, want) {
			t.Fatalf("expected %q in %v", want, fr.calls)
		}
	}

	// Crash cleanup must NOT disable unrelated foreign ports (e.g. 7890).
	frForeign := &fakeRunner{proxyOn: true, server: "127.0.0.1", port: "7890"}
	mgrForeign := NewDarwinManager(frForeign)
	if err := mgrForeign.DisableServices(nil); err != nil {
		t.Fatalf("DisableServices foreign port failed: %v", err)
	}
	for _, c := range frForeign.calls {
		if strings.Contains(c, "proxystate") || strings.Contains(c, "bypassdomains") {
			t.Fatalf("DisableServices must not clear unrelated port 7890: %s", c)
		}
	}

	// Proxy Guard does not re-apply when already matching.
	frGuard := &fakeRunner{proxyOn: true, server: "127.0.0.1", port: "7893"}
	mgrGuard := NewDarwinManager(frGuard)
	reapplied, err := mgrGuard.EnsureApplied("127.0.0.1", 7893, DefaultBypassDomains(false))
	if err != nil || reapplied {
		t.Fatalf("expected no reapply when matching, got reapplied=%v err=%v", reapplied, err)
	}

	// Proxy Guard re-applies when macOS drifted/cleared proxy after SSID change.
	frGuard.proxyOn = false
	frGuard.calls = nil
	reapplied, err = mgrGuard.EnsureApplied("127.0.0.1", 7893, DefaultBypassDomains(false))
	if err != nil || !reapplied {
		t.Fatalf("expected reapply after drift, got reapplied=%v err=%v", reapplied, err)
	}
	if !slices.Contains(frGuard.calls, "networksetup -setwebproxy Wi-Fi 127.0.0.1 7893") {
		t.Fatalf("expected proxy re-enabled on Wi-Fi, got %v", frGuard.calls)
	}
}
