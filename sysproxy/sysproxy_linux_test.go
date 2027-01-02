//go:build linux

package sysproxy

import (
	"fmt"
	"strings"
	"testing"
)

func TestLinuxManagerGNOMEEnableDisable(t *testing.T) {
	var calls []string
	mgr := &LinuxManager{
		port: DefaultMixedPort,
		look: func(name string) (string, error) {
			if name == "gsettings" {
				return "/usr/bin/gsettings", nil
			}
			return "", fmt.Errorf("not found")
		},
		run: func(name string, args ...string) (string, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return "", nil
		},
	}
	if err := mgr.Enable("127.0.0.1", 7893, []string{"localhost", "127.0.0.1"}); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	if touched := mgr.TouchedServices(); len(touched) != 1 || touched[0] != "gnome" {
		t.Fatalf("unexpected touched services: %v", touched)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "gsettings set org.gnome.system.proxy mode manual") {
		t.Fatalf("expected gnome manual mode set, got %v", calls)
	}
	calls = nil
	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "gsettings set org.gnome.system.proxy mode none") {
		t.Fatalf("expected gnome mode none, got %v", calls)
	}
}

func TestLinuxManagerKDEEnableDisable(t *testing.T) {
	var calls []string
	mgr := &LinuxManager{
		port: DefaultMixedPort,
		look: func(name string) (string, error) {
			if name == "kwriteconfig6" || name == "dbus-send" {
				return "/usr/bin/" + name, nil
			}
			return "", fmt.Errorf("not found")
		},
		run: func(name string, args ...string) (string, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return "", nil
		},
	}
	if err := mgr.Enable("127.0.0.1", 7893, []string{"localhost"}); err != nil {
		t.Fatalf("Enable failed: %v", err)
	}
	joined := strings.Join(calls, "\n")
	if !strings.Contains(joined, "kwriteconfig6 --file kioslaverc --group Proxy Settings --key ProxyType 1") {
		t.Fatalf("missing KDE ProxyType=1 write: %s", joined)
	}
	if !strings.Contains(joined, "dbus-send --type=signal /KIO/Scheduler") {
		t.Fatalf("missing KDE dbus reparse signal: %s", joined)
	}
	calls = nil
	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	if !strings.Contains(strings.Join(calls, "\n"), "ProxyType 0") {
		t.Fatalf("expected KDE ProxyType=0 on disable, got %v", calls)
	}
}

func TestLinuxManagerUntrackedLoopbackCleanup(t *testing.T) {
	state := map[string]string{
		"mode": "'manual'",
		"host": "'127.0.0.1'",
		"port": "7890", // foreign port: must NOT be cleared
	}
	var setCalls []string
	mgr := &LinuxManager{
		port: 7893,
		look: func(name string) (string, error) {
			if name == "gsettings" {
				return "/usr/bin/gsettings", nil
			}
			return "", fmt.Errorf("not found")
		},
		run: func(name string, args ...string) (string, error) {
			if len(args) >= 3 && args[0] == "get" {
				switch args[2] {
				case "mode":
					return state["mode"], nil
				case "host":
					return state["host"], nil
				case "port":
					return state["port"], nil
				}
			}
			if len(args) >= 1 && args[0] == "set" {
				setCalls = append(setCalls, strings.Join(args, " "))
			}
			return "", nil
		},
	}
	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	if len(setCalls) != 0 {
		t.Fatalf("must not disturb foreign proxy port 7890, got %v", setCalls)
	}

	state["port"] = "7893"
	if err := mgr.Disable(); err != nil {
		t.Fatalf("Disable failed: %v", err)
	}
	if len(setCalls) != 1 || !strings.Contains(setCalls[0], "mode none") {
		t.Fatalf("expected Chaka leftover 7893 cleared, got %v", setCalls)
	}
}

func TestLinuxManagerHeadlessNoop(t *testing.T) {
	mgr := &LinuxManager{
		port: DefaultMixedPort,
		look: func(string) (string, error) { return "", fmt.Errorf("not found") },
		run:  func(string, ...string) (string, error) { return "", fmt.Errorf("should not execute") },
	}
	if err := mgr.Enable("127.0.0.1", 7893, []string{"localhost"}); err != nil {
		t.Fatalf("headless Enable should be no-op: %v", err)
	}
	if err := mgr.Disable(); err != nil {
		t.Fatalf("headless Disable should be no-op: %v", err)
	}
}
