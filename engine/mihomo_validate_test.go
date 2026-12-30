//go:build with_gvisor

package engine

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/asumi39/chaka-core/overlay"
)

func TestMihomoValidatesCompiledTunOverlayWithFakeIPFilterAndSniffer(t *testing.T) {
	compiled, err := overlay.Compile([]byte(testBaseYAML), overlay.Options{
		Mode:           "rule",
		MixedPort:      7893,
		EnableTUN:      true,
		ControllerAddr: "127.0.0.1:19090",
	})
	if err != nil {
		t.Fatalf("overlay.Compile failed: %v", err)
	}
	mk, err := NewMihomoKernel(t.TempDir())
	if err != nil {
		t.Fatalf("NewMihomoKernel failed: %v", err)
	}
	if err := mk.Validate(compiled); err != nil {
		t.Fatalf("mihomo rejected compiled TUN overlay:\n%s\nerr: %v", string(compiled), err)
	}
}

func TestMihomoStartFailsOnInvalidMobileTunFD(t *testing.T) {
	if os.Getenv("CHAKA_TEST_INVALID_TUN_FD") != "1" {
		// Isolate from earlier tests in this process so upstream mihomo's autoCloseProxyAdapter
		// GC finalizer cannot race with executor.ApplyConfig's unsynchronized log.SetLevel call.
		cmd := exec.Command(os.Args[0], "-test.run=^TestMihomoStartFailsOnInvalidMobileTunFD$")
		cmd.Env = append(os.Environ(), "CHAKA_TEST_INVALID_TUN_FD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("subprocess failed: %v\n%s", err, string(out))
		}
		return
	}

	compiled, err := overlay.Compile([]byte(testBaseYAML), overlay.Options{
		Mode:           "rule",
		MixedPort:      0,
		EnableTUN:      true,
		TunFD:          999999,
		ControllerAddr: "",
	})
	if err != nil {
		t.Fatalf("overlay.Compile failed: %v", err)
	}
	// Avoid upstream mihomo dns.ReCreateServer's unsynchronized bind goroutines during immediate error teardown.
	testCfg := []byte(strings.Replace(string(compiled), "listen: 127.0.0.1:1053", "listen: \"\"", 1))
	mk, err := NewMihomoKernel(t.TempDir())
	if err != nil {
		t.Fatalf("NewMihomoKernel failed: %v", err)
	}
	mk.SetMobileMode(true)
	startErr := mk.Start(testCfg)
	if startErr == nil {
		_ = mk.Stop()
		t.Fatalf("expected Start() with invalid mobile TUN FD to return an error")
	}
	if !strings.Contains(startErr.Error(), "TUN listener failed to start") {
		t.Fatalf("unexpected error message: %v", startErr)
	}
	if !strings.Contains(startErr.Error(), "bad file descriptor") && !strings.Contains(startErr.Error(), "Start TUN listening error") {
		t.Fatalf("expected underlying TUN error details, got: %v", startErr)
	}
	if mk.running {
		t.Fatalf("expected kernel running=false after failed Start()")
	}
}
