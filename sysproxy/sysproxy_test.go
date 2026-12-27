//go:build darwin

package sysproxy

import (
	"slices"
	"strings"
	"testing"
)

type fakeRunner struct {
	calls []string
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

	// Idempotent second disable performs zero calls.
	before := len(fr.calls)
	if err := mgr.Disable(); err != nil {
		t.Fatalf("second Disable failed: %v", err)
	}
	if len(fr.calls) != before {
		t.Fatalf("expected idempotent second disable to run no commands")
	}
}
