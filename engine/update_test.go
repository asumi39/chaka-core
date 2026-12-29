package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

func TestBackendUpdateFeedCacheAutoCheckAndUnbindReset(t *testing.T) {
	calls := 0
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"latest_version":"0.4.0","min_version":"0.3.0","download_url":"https://example.com/0.4.0.dmg"}`))
	}))
	defer feedSrv.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub/tokupd123456/chaka/bootstrap":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"api_version": "1.0",
				"user": {"code": "alice", "quota": {}, "daily_traffic": []},
				"nodes": [{"name":"🇺🇸DR-Hysteria2","region":"us","tier":"direct","protocol":"hysteria2","title":"Hysteria2"}],
				"config": {"etag": "\"v1\"", "update_interval_secs": 3600},
				"runtime": {
					"brand": "Chaka",
					"update": {"feed_url": "` + feedSrv.URL + `/update.json"}
				}
			}`))
		case "/sub/tokupd123456/chaka/config":
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte("proxies:\n  - { name: \"🇺🇸DR-Hysteria2\", type: hysteria2, server: edge1.example.com, port: 443 }\nproxy-groups:\n  - { name: PROXY, type: select, proxies: [\"🇺🇸DR-Hysteria2\", DIRECT] }\nrules:\n  - MATCH,PROXY\n"))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	ctrl, err := NewController(Options{DataDir: dir, Kernel: NewStubKernel()})
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	// Unconfigured before sign-in -> no network calls
	info0, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{Force: true})
	if err != nil || info0.Status != v1.UpdateUnconfigured || calls != 0 {
		t.Fatalf("expected unconfigured with 0 calls, got %+v err=%v calls=%d", info0, err, calls)
	}

	// Disable auto-check so BindAccount doesn't race the explicit check below
	autoOff := false
	if _, err := ctrl.SetUpdateConfig(v1.SetUpdateConfigParams{AutoCheck: &autoOff}); err != nil {
		t.Fatalf("SetUpdateConfig failed: %v", err)
	}
	if _, err := ctrl.BindAccount(context.Background(), srv.URL+"/sub/tokupd123456"); err != nil {
		t.Fatalf("BindAccount failed: %v", err)
	}

	// Force check fetches backend-advertised manifest and persists update_config.json
	info1, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{CurrentVersion: "0.2.0", Force: true})
	if err != nil || info1.Status != v1.UpdateRequired || info1.Source != "backend" || calls != 1 {
		t.Fatalf("expected backend update_required with 1 call, got %+v err=%v calls=%d", info1, err, calls)
	}
	if _, err := os.Stat(filepath.Join(dir, "update_config.json")); err != nil {
		t.Fatalf("expected update_config.json persisted: %v", err)
	}

	// Non-forced repeat check uses cache
	info2, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{CurrentVersion: "0.2.0", Force: false})
	if err != nil || info2.Status != v1.UpdateRequired || calls != 1 {
		t.Fatalf("expected cached response with still 1 call, got %+v err=%v calls=%d", info2, err, calls)
	}

	// UnbindAccount clears backend update state while keeping AutoCheck preference
	afterUnbind := ctrl.UnbindAccount()
	if afterUnbind.Update == nil || afterUnbind.Update.Status != v1.UpdateUnconfigured || afterUnbind.Update.Source != "none" || afterUnbind.Update.AutoCheck {
		t.Fatalf("expected unconfigured update state keeping autoCheck=false after unbind, got %+v", afterUnbind.Update)
	}
}

func TestLiveRuntimeJSONSyncUpdatesSettingsAndMinVersion(t *testing.T) {
	stage := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub/toksync12345/chaka/bootstrap":
			w.Header().Set("Content-Type", "application/json")
			if stage == 1 {
				_, _ = w.Write([]byte(`{
					"api_version": "1.0",
					"user": {"code": "eve", "quota": {}, "daily_traffic": []},
					"nodes": [{"name":"🇺🇸DR-Hysteria2","region":"us","tier":"direct","protocol":"hysteria2","title":"Hysteria2"}],
					"config": {"etag": "\"v1\"", "update_interval_secs": 3600},
					"runtime": {
						"brand": "ChakaOne",
						"service": "one.example.com",
						"update_interval_secs": 1800,
						"delay_test_url": "https://probe1.example.com/204",
						"portal_url": "https://portal1.example.com/",
						"update": {"latest_version": "0.2.0"}
					}
				}`))
			} else {
				_, _ = w.Write([]byte(`{
					"api_version": "1.0",
					"user": {"code": "eve", "quota": {}, "daily_traffic": []},
					"nodes": [{"name":"🇺🇸DR-Hysteria2","region":"us","tier":"direct","protocol":"hysteria2","title":"Hysteria2"}],
					"config": {"etag": "\"v1\"", "update_interval_secs": 900},
					"runtime": {
						"brand": "ChakaTwo",
						"service": "two.example.com",
						"update_interval_secs": 900,
						"delay_test_url": "https://probe2.example.com/204",
						"portal_url": "https://portal2.example.com/",
						"update": {"latest_version": "0.3.1", "min_version": "0.3.0", "download_url": "https://dl.example.com/0.3.1.dmg"}
					}
				}`))
			}
		case "/sub/toksync12345/chaka/config":
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte("proxies:\n  - { name: \"🇺🇸DR-Hysteria2\", type: hysteria2, server: edge1.example.com, port: 443 }\nproxy-groups:\n  - { name: PROXY, type: select, proxies: [\"🇺🇸DR-Hysteria2\", DIRECT] }\nrules:\n  - MATCH,PROXY\n"))
		}
	}))
	defer srv.Close()

	ctrl, err := NewController(Options{DataDir: t.TempDir(), Kernel: NewStubKernel()})
	if err != nil {
		t.Fatal(err)
	}
	snap1, err := ctrl.BindAccount(context.Background(), srv.URL+"/sub/toksync12345")
	if err != nil {
		t.Fatalf("BindAccount failed: %v", err)
	}
	if snap1.Account.Service != "one.example.com" || snap1.Account.DelayTestURL != "https://probe1.example.com/204" || snap1.Account.UpdateIntervalSecs != 1800 {
		t.Fatalf("unexpected initial runtime fields: %+v", snap1.Account)
	}

	stage = 2
	snap2, err := ctrl.RefreshAccount(context.Background())
	if err != nil {
		t.Fatalf("RefreshAccount failed: %v", err)
	}
	if snap2.Account.Service != "two.example.com" || snap2.Account.Title != "ChakaTwo" || snap2.Account.DelayTestURL != "https://probe2.example.com/204" || snap2.Account.PortalURL != "https://portal2.example.com/" || snap2.Account.UpdateIntervalSecs != 900 {
		t.Fatalf("unexpected updated runtime fields: %+v", snap2.Account)
	}

	var last *v1.UpdateInfo
	for i := 0; i < 40; i++ {
		last = ctrl.Snapshot().Update
		if last != nil && last.Status == v1.UpdateRequired && last.MinVersion == "0.3.0" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("expected async update check to observe min_version 0.3.0, got %+v", last)
}

func TestAnnouncementSyncAndClearOnRefresh(t *testing.T) {
	stage := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub/tokann123456/chaka/bootstrap":
			w.Header().Set("Content-Type", "application/json")
			if stage == 1 {
				_, _ = w.Write([]byte(`{
					"api_version": "1.0",
					"user": {"code": "frank", "quota": {}, "daily_traffic": []},
					"nodes": [{"name":"🇺🇸DR-Hysteria2","region":"us","tier":"direct","protocol":"hysteria2","title":"Hysteria2"}],
					"config": {"etag": "\"v1\"", "update_interval_secs": 3600},
					"runtime": {
						"announcement": {"id": "ann-1", "title": "Hi", "url": "https://notice.example.com/1"}
					}
				}`))
			} else {
				_, _ = w.Write([]byte(`{
					"api_version": "1.0",
					"user": {"code": "frank", "quota": {}, "daily_traffic": []},
					"nodes": [{"name":"🇺🇸DR-Hysteria2","region":"us","tier":"direct","protocol":"hysteria2","title":"Hysteria2"}],
					"config": {"etag": "\"v1\"", "update_interval_secs": 3600},
					"runtime": {}
				}`))
			}
		case "/sub/tokann123456/chaka/config":
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte("proxies:\n  - { name: \"🇺🇸DR-Hysteria2\", type: hysteria2, server: edge1.example.com, port: 443 }\nproxy-groups:\n  - { name: PROXY, type: select, proxies: [\"🇺🇸DR-Hysteria2\", DIRECT] }\nrules:\n  - MATCH,PROXY\n"))
		}
	}))
	defer srv.Close()

	ctrl, err := NewController(Options{DataDir: t.TempDir(), Kernel: NewStubKernel()})
	if err != nil {
		t.Fatal(err)
	}
	snap1, err := ctrl.BindAccount(context.Background(), srv.URL+"/sub/tokann123456")
	if err != nil {
		t.Fatal(err)
	}
	if snap1.Announcement == nil || snap1.Announcement.ID != "ann-1" {
		t.Fatalf("expected ann-1, got %+v", snap1.Announcement)
	}

	stage = 2
	snap2, err := ctrl.RefreshAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap2.Announcement != nil {
		t.Fatalf("expected announcement cleared on refresh, got %+v", snap2.Announcement)
	}
}

func TestBackgroundUpdateCheckPreservesClientVersionAndPlatform(t *testing.T) {
	calls := 0
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{
			"schema_version": 1,
			"platforms": {
				"darwin-arm64": {"latest_version": "0.1.1", "download_url": "https://example.com/mac.zip"},
				"android-arm64": {"latest_version": "0.1.0", "download_url": "https://example.com/and.apk"}
			}
		}`))
	}))
	defer feedSrv.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub/tokbg1234567/chaka/bootstrap":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"api_version": "1.0",
				"user": {"code": "gina", "quota": {}, "daily_traffic": []},
				"nodes": [{"name":"🇺🇸DR-Hysteria2","region":"us","tier":"direct","protocol":"hysteria2","title":"Hysteria2"}],
				"config": {"etag": "\"v1\"", "update_interval_secs": 3600},
				"runtime": {
					"brand": "Chaka",
					"update": {"feed_url": "` + feedSrv.URL + `/update.json"}
				}
			}`))
		case "/sub/tokbg1234567/chaka/config":
			w.Header().Set("ETag", `"v1"`)
			_, _ = w.Write([]byte("proxies:\n  - { name: \"🇺🇸DR-Hysteria2\", type: hysteria2, server: edge1.example.com, port: 443 }\nproxy-groups:\n  - { name: PROXY, type: select, proxies: [\"🇺🇸DR-Hysteria2\", DIRECT] }\nrules:\n  - MATCH,PROXY\n"))
		}
	}))
	defer srv.Close()

	ctrl, err := NewController(Options{DataDir: t.TempDir(), Kernel: NewStubKernel()})
	if err != nil {
		t.Fatal(err)
	}
	autoOff := false
	if _, err := ctrl.SetUpdateConfig(v1.SetUpdateConfigParams{AutoCheck: &autoOff}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.BindAccount(context.Background(), srv.URL+"/sub/tokbg1234567"); err != nil {
		t.Fatal(err)
	}

	info1, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{
		CurrentVersion: "0.1.0",
		Platform:       "android-arm64",
		Force:          true,
	})
	if err != nil || info1.Status != v1.UpdateUpToDate || info1.CurrentVersion != "0.1.0" || calls != 1 {
		t.Fatalf("expected android-arm64 up_to_date with 1 call, got %+v err=%v calls=%d", info1, err, calls)
	}

	// Background check with empty CurrentVersion/Platform must reuse persisted client version & platform and hit cache.
	info2, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{Force: false})
	if err != nil || info2.Status != v1.UpdateUpToDate || info2.CurrentVersion != "0.1.0" || calls != 1 {
		t.Fatalf("expected cached android-arm64 up_to_date without extra call, got %+v err=%v calls=%d", info2, err, calls)
	}

	// Forced background check with empty CurrentVersion/Platform must still evaluate as android-arm64 0.1.0 (not CoreVersion/host OS).
	info3, err := ctrl.CheckUpdate(context.Background(), v1.CheckUpdateParams{Force: true})
	if err != nil || info3.Status != v1.UpdateUpToDate || info3.CurrentVersion != "0.1.0" || calls != 2 {
		t.Fatalf("expected forced background check to keep android-arm64 0.1.0, got %+v err=%v calls=%d", info3, err, calls)
	}
}
