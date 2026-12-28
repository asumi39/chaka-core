package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

func TestUpdateSourcePriorityCustomOverrideAndCache(t *testing.T) {
	t.Setenv("CHAKA_ALLOW_INSECURE_UPDATE_FEED", "1")

	calls := 0
	customSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"latest_version":"0.4.0","min_version":"0.3.0","download_url":"https://example.com/0.4.0.dmg"}`))
	}))
	defer customSrv.Close()

	dir := t.TempDir()
	ctrl, err := NewController(Options{
		DataDir: dir,
		Kernel:  NewStubKernel(),
	})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	// Unconfigured by default -> no network calls
	info0, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{Force: true})
	if err != nil || info0.Status != v1.UpdateUnconfigured || calls != 0 {
		t.Fatalf("expected unconfigured with 0 calls, got %+v err=%v calls=%d", info0, err, calls)
	}

	// Set custom feed override
	feed := customSrv.URL + "/update.json"
	auto := true
	cfgInfo, err := ctrl.SetUpdateConfig(v1.SetUpdateConfigParams{FeedURL: &feed, AutoCheck: &auto})
	if err != nil || cfgInfo.CustomFeedURL != feed || cfgInfo.Source != "custom" {
		t.Fatalf("SetUpdateConfig failed: %+v err=%v", cfgInfo, err)
	}

	// Force check fetches manifest and persists update_config.json
	info1, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{CurrentVersion: "0.2.0", Force: true})
	if err != nil || info1.Status != v1.UpdateRequired || calls != 1 {
		t.Fatalf("expected update_required with 1 call, got %+v err=%v calls=%d", info1, err, calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "update_config.json")); err != nil {
		t.Fatalf("expected update_config.json persisted: %v", err)
	}

	// Non-forced repeat check uses cache
	info2, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{CurrentVersion: "0.2.0", Force: false})
	if err != nil || info2.Status != v1.UpdateRequired || calls != 1 {
		t.Fatalf("expected cached response with still 1 call, got %+v err=%v calls=%d", info2, err, calls)
	}

	// Snapshot includes Update field
	snap := ctrl.Snapshot()
	if snap.Update == nil || snap.Update.Status != v1.UpdateRequired {
		t.Fatalf("expected snapshot.Update populated, got %+v", snap.Update)
	}
}
