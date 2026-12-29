//go:build with_gvisor

package engine

import (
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
