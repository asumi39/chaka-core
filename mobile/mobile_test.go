//go:build with_gvisor

package mobile

import (
	"encoding/json"
	"testing"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

func TestInitCallShutdownReinitLifecycle(t *testing.T) {
	dir1 := t.TempDir()
	defer Shutdown()

	if err := Init(dir1, 0); err != nil {
		t.Fatalf("first Init failed: %v", err)
	}

	reqRaw, _ := json.Marshal(v1.Request{ID: "1", Version: v1.Version, Method: "core.version"})
	respRaw := Call(string(reqRaw))
	var resp v1.Response
	if err := json.Unmarshal([]byte(respRaw), &resp); err != nil {
		t.Fatalf("unmarshal core.version response: %v (%s)", err, respRaw)
	}
	if resp.Error != nil {
		t.Fatalf("unexpected RPC error: %+v", resp.Error)
	}

	Shutdown()

	afterRaw := Call(string(reqRaw))
	var after v1.Response
	if err := json.Unmarshal([]byte(afterRaw), &after); err != nil {
		t.Fatalf("unmarshal post-shutdown response: %v (%s)", err, afterRaw)
	}
	if after.Error == nil || after.Error.Code != "not_initialized" {
		t.Fatalf("expected not_initialized after Shutdown, got %+v", after)
	}

	if err := PrefetchAssets(0); err == nil {
		t.Fatalf("expected PrefetchAssets before Init to fail")
	}
	dir2 := t.TempDir()
	if err := Init(dir2, 0); err != nil {
		t.Fatalf("re-Init after Shutdown failed: %v", err)
	}
	if err := PrefetchAssets(5); err != nil {
		t.Fatalf("PrefetchAssets on empty initialized dir failed: %v", err)
	}
	reinitRaw := Call(string(reqRaw))
	var reinit v1.Response
	if err := json.Unmarshal([]byte(reinitRaw), &reinit); err != nil {
		t.Fatalf("unmarshal re-init response: %v (%s)", err, reinitRaw)
	}
	if reinit.Error != nil {
		t.Fatalf("unexpected error after re-Init: %+v", reinit.Error)
	}
}

func TestConfigureMobileMemoryDefaults(t *testing.T) {
	if DefaultIOSMemoryLimitMB != 36 {
		t.Fatalf("expected DefaultIOSMemoryLimitMB == 36, got %d", DefaultIOSMemoryLimitMB)
	}
	ConfigureMobileMemory(0)
}

