package updater

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.2.0", "0.2.0", 0},
		{"v0.2.0", "0.2", 0},
		{"0.2.0", "0.3.0", -1},
		{"0.10.0", "0.2.9", 1},
		{"1.0.0-alpha.1", "1.0.0-alpha.2", -1},
		{"1.0.0-rc.1", "1.0.0", -1},
		{"1.0.0+build.1", "1.0.0", 0},
	}
	for _, tc := range cases {
		got, ok := CompareVersions(tc.a, tc.b)
		if !ok || got != tc.want {
			t.Fatalf("CompareVersions(%q, %q) = (%d, %v), want (%d, true)", tc.a, tc.b, got, ok, tc.want)
		}
	}
	if got := MaxVersion("0.2.0", "0.4.0"); got != "0.4.0" {
		t.Fatalf("MaxVersion failed: got %q", got)
	}
}

func TestUnconfiguredReturnsWithoutNetwork(t *testing.T) {
	res := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion: "0.2.0",
		AutoCheck:      true,
	})
	if res.Info.Status != v1.UpdateUnconfigured {
		t.Fatalf("expected unconfigured, got %+v", res.Info)
	}
}

func TestChakaManifestPlatformAndRequiredFloor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"schema_version": 1,
			"latest_version": "0.3.0",
			"min_version": "0.2.5",
			"notes_url": "https://example.com/releases/0.3.0",
			"platforms": {
				"darwin-arm64": {
					"download_url": "https://example.com/Chaka-0.3.0-macos-arm64.dmg",
					"sha256": "deadbeef"
				}
			}
		}`))
	}))
	defer srv.Close()

	c := NewClient()
	// Below min_version -> update_required
	res := c.Check(context.Background(), CheckRequest{
		CurrentVersion: "0.2.0",
		Platform:       "darwin-arm64",
		FeedURL:        srv.URL,
		Source:         "backend",
		AutoCheck:      true,
	})
	if res.Info.Status != v1.UpdateRequired {
		t.Fatalf("expected update_required, got %+v", res.Info)
	}
	if res.Info.SHA256 != "deadbeef" || res.Info.DownloadURL != "https://example.com/Chaka-0.3.0-macos-arm64.dmg" {
		t.Fatalf("unexpected platform override: %+v", res.Info)
	}

	// Between min_version and latest_version -> update_available
	res2 := c.Check(context.Background(), CheckRequest{
		CurrentVersion: "0.2.5",
		Platform:       "darwin-arm64",
		FeedURL:        srv.URL,
	})
	if res2.Info.Status != v1.UpdateAvailable {
		t.Fatalf("expected update_available, got %+v", res2.Info)
	}

	// At latest_version -> up_to_date
	res3 := c.Check(context.Background(), CheckRequest{
		CurrentVersion: "0.3.0",
		Platform:       "darwin-arm64",
		FeedURL:        srv.URL,
	})
	if res3.Info.Status != v1.UpdateUpToDate {
		t.Fatalf("expected up_to_date, got %+v", res3.Info)
	}
}

func TestManifestSilentMigrationAndFallback(t *testing.T) {
	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest_version":"0.4.0","download_url":"https://example.com/v0.4.0.dmg"}`))
	}))
	defer newSrv.Close()

	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest_version":"0.3.0","feed_url":"` + newSrv.URL + `/manifest.json"}`))
	}))
	defer oldSrv.Close()

	res := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion: "0.2.0",
		FeedURL:        oldSrv.URL + "/manifest.json",
		Source:         "backend",
	})
	if res.MigratedFeedURL != newSrv.URL+"/manifest.json" {
		t.Fatalf("expected migrated feed URL %s, got %q", newSrv.URL+"/manifest.json", res.MigratedFeedURL)
	}
	if res.Info.LatestVersion != "0.4.0" {
		t.Fatalf("expected probed latest 0.4.0, got %+v", res.Info)
	}

	// Fallback when primary fails
	resFB := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion:   "0.2.0",
		FeedURL:          "http://127.0.0.1:1/unreachable",
		FallbackFeedURLs: []string{newSrv.URL + "/manifest.json"},
	})
	if resFB.Info.Status != v1.UpdateAvailable || resFB.Info.LatestVersion != "0.4.0" {
		t.Fatalf("expected fallback success, got %+v", resFB.Info)
	}
}

func TestPermanentRedirectMigratesFeed(t *testing.T) {
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest_version":"0.5.0","download_url":"https://example.com/0.5.0.dmg"}`))
	}))
	defer dest.Close()

	orig := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL+"/update.json", http.StatusPermanentRedirect)
	}))
	defer orig.Close()

	res := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion: "0.2.0",
		FeedURL:        orig.URL + "/update.json",
	})
	if res.MigratedFeedURL != dest.URL+"/update.json" || res.Info.LatestVersion != "0.5.0" {
		t.Fatalf("expected 308 redirect migration, got migrated=%q info=%+v", res.MigratedFeedURL, res.Info)
	}
}

func TestGitHubReleaseParsingAndMinMarker(t *testing.T) {
	expectedHash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS.txt" {
			_, _ = w.Write([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  Chaka-0.3.1-macos-arm64.dmg\n" +
				expectedHash + " *./Chaka-0.3.1-macos-arm64.zip\n"))
			return
		}
		_, _ = w.Write([]byte(`{
			"tag_name": "v0.3.1",
			"html_url": "https://example.com/releases/tag/v0.3.1",
			"body": "Performance improvements\n<!-- chaka-min-version: 0.3.0 -->",
			"assets": [
				{"name": "Chaka-0.3.1-macos-arm64.zip", "browser_download_url": "` + srv.URL + `/Chaka-0.3.1-macos-arm64.zip"},
				{"name": "Chaka-0.3.1-macos-arm64.dmg", "browser_download_url": "` + srv.URL + `/Chaka-0.3.1-macos-arm64.dmg"},
				{"name": "SHA256SUMS.txt", "browser_download_url": "` + srv.URL + `/SHA256SUMS.txt"}
			]
		}`))
	}))
	defer srv.Close()

	res := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion: "0.2.0",
		Platform:       "darwin-arm64",
		FeedURL:        srv.URL,
	})
	if res.Info.Status != v1.UpdateRequired || res.Info.MinVersion != "0.3.0" || res.Info.LatestVersion != "0.3.1" {
		t.Fatalf("unexpected GitHub release evaluation: %+v", res.Info)
	}
	if res.Info.DownloadURL != srv.URL+"/Chaka-0.3.1-macos-arm64.zip" {
		t.Fatalf("expected zip asset preferred on darwin, got %q", res.Info.DownloadURL)
	}
	if res.Info.SHA256 != expectedHash {
		t.Fatalf("expected SHA256 %q, got %q", expectedHash, res.Info.SHA256)
	}
}

func TestInlineOnlyMetadataAndStrictMinMerge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"latest_version":"0.2.5","min_version":"0.1.0"}`))
	}))
	defer srv.Close()

	// Backend inline min_version is higher than manifest min_version -> stricter wins.
	res := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion:    "0.2.0",
		FeedURL:           srv.URL,
		InlineMinVersion:  "0.2.2",
		InlineDownloadURL: "https://example.com/dl",
	})
	if res.Info.Status != v1.UpdateRequired || res.Info.MinVersion != "0.2.2" {
		t.Fatalf("expected stricter inline min_version 0.2.2, got %+v", res.Info)
	}

	// Inline-only (no feed URL)
	inlineOnly := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion:      "0.2.0",
		Source:              "inline",
		InlineLatestVersion: "0.2.1",
		InlineDownloadURL:   "https://example.com/dl",
	})
	if inlineOnly.Info.Status != v1.UpdateAvailable || inlineOnly.Info.DownloadURL != "https://example.com/dl" {
		t.Fatalf("unexpected inline-only result: %+v", inlineOnly.Info)
	}
}

func TestAndroidAPKSelectionAndSHA256(t *testing.T) {
	armHash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	x64Hash := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	uniHash := "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS.txt" {
			_, _ = w.Write([]byte(
				armHash + "  Chaka-0.3.0-android-arm64.apk\n" +
					x64Hash + "  Chaka-0.3.0-android-x86_64.apk\n" +
					uniHash + "  Chaka-0.3.0-android-universal.apk\n",
			))
			return
		}
		_, _ = w.Write([]byte(`{
			"tag_name": "v0.3.0",
			"assets": [
				{"name": "Chaka-0.3.0-android-arm64.apk", "browser_download_url": "` + srv.URL + `/Chaka-0.3.0-android-arm64.apk"},
				{"name": "Chaka-0.3.0-android-x86_64.apk", "browser_download_url": "` + srv.URL + `/Chaka-0.3.0-android-x86_64.apk"},
				{"name": "Chaka-0.3.0-android-universal.apk", "browser_download_url": "` + srv.URL + `/Chaka-0.3.0-android-universal.apk"},
				{"name": "SHA256SUMS.txt", "browser_download_url": "` + srv.URL + `/SHA256SUMS.txt"}
			]
		}`))
	}))
	defer srv.Close()

	c := NewClient()
	armRes := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "android-arm64", FeedURL: srv.URL})
	if armRes.Info.DownloadURL != srv.URL+"/Chaka-0.3.0-android-arm64.apk" || armRes.Info.SHA256 != armHash {
		t.Fatalf("android-arm64 mismatch: %+v", armRes.Info)
	}
	x64Res := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "android-amd64", FeedURL: srv.URL})
	if x64Res.Info.DownloadURL != srv.URL+"/Chaka-0.3.0-android-x86_64.apk" || x64Res.Info.SHA256 != x64Hash {
		t.Fatalf("android-amd64 mismatch: %+v", x64Res.Info)
	}
	fbRes := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "android-armeabi-v7a", FeedURL: srv.URL})
	if fbRes.Info.DownloadURL != srv.URL+"/Chaka-0.3.0-android-universal.apk" || fbRes.Info.SHA256 != uniHash {
		t.Fatalf("android universal fallback mismatch: %+v", fbRes.Info)
	}
}

func TestIOSIPASelectionAndSHA256(t *testing.T) {
	ipaHash := "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS.txt" {
			_, _ = w.Write([]byte(ipaHash + "  Chaka-0.3.0-ios-arm64-unsigned.ipa\n"))
			return
		}
		_, _ = w.Write([]byte(`{
			"tag_name": "v0.3.0",
			"assets": [
				{"name": "Chaka-0.3.0-ios-arm64-unsigned.ipa", "browser_download_url": "` + srv.URL + `/Chaka-0.3.0-ios-arm64-unsigned.ipa"},
				{"name": "SHA256SUMS.txt", "browser_download_url": "` + srv.URL + `/SHA256SUMS.txt"}
			]
		}`))
	}))
	defer srv.Close()

	res := NewClient().Check(context.Background(), CheckRequest{
		CurrentVersion: "0.1.0",
		Platform:       "ios-arm64",
		FeedURL:        srv.URL,
	})
	if res.Info.DownloadURL != srv.URL+"/Chaka-0.3.0-ios-arm64-unsigned.ipa" || res.Info.SHA256 != ipaHash {
		t.Fatalf("ios-arm64 mismatch: %+v", res.Info)
	}
}

func TestGitHubReleaseRejectsCrossOSAssets(t *testing.T) {
	macHash := "1111111111111111111111111111111111111111111111111111111111111111"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS.txt":
			_, _ = w.Write([]byte(macHash + "  Chaka-0.1.1-macos-arm64.zip\n"))
		case "/fallback.json":
			_, _ = w.Write([]byte(`{
				"schema_version": 1,
				"platforms": {
					"windows-arm64": {
						"latest_version": "0.1.1",
						"download_url": "https://example.com/Chaka-0.1.1-windows-arm64-portable.zip",
						"sha256": "2222222222222222222222222222222222222222222222222222222222222222"
					}
				}
			}`))
		default:
			_, _ = w.Write([]byte(`{
				"tag_name": "v0.1.1",
				"html_url": "https://example.com/releases/tag/v0.1.1",
				"assets": [
					{"name": "Chaka-0.1.1-macos-arm64.zip", "browser_download_url": "` + srv.URL + `/Chaka-0.1.1-macos-arm64.zip"},
					{"name": "Chaka-0.1.1-macos-arm64.dmg", "browser_download_url": "` + srv.URL + `/Chaka-0.1.1-macos-arm64.dmg"},
					{"name": "SHA256SUMS.txt", "browser_download_url": "` + srv.URL + `/SHA256SUMS.txt"}
				]
			}`))
		}
	}))
	defer srv.Close()

	c := NewClient()
	for _, plat := range []string{"windows-arm64", "windows-amd64", "android-arm64", "ios-arm64", "linux-amd64"} {
		res := c.Check(context.Background(), CheckRequest{
			CurrentVersion: "0.1.0",
			Platform:       plat,
			FeedURL:        srv.URL + "/latest",
		})
		if res.Info.Status != v1.UpdateError || res.Info.DownloadURL != "" {
			t.Fatalf("expected UpdateError with empty download URL for %s against macOS release, got %+v", plat, res.Info)
		}
	}

	macRes := c.Check(context.Background(), CheckRequest{
		CurrentVersion: "0.1.0",
		Platform:       "darwin-arm64",
		FeedURL:        srv.URL + "/latest",
	})
	if macRes.Info.Status != v1.UpdateAvailable || macRes.Info.DownloadURL != srv.URL+"/Chaka-0.1.1-macos-arm64.zip" || macRes.Info.SHA256 != macHash {
		t.Fatalf("expected darwin-arm64 match, got %+v", macRes.Info)
	}

	fbRes := c.Check(context.Background(), CheckRequest{
		CurrentVersion:   "0.1.0",
		Platform:         "windows-arm64",
		FeedURL:          srv.URL + "/latest",
		FallbackFeedURLs: []string{srv.URL + "/fallback.json"},
	})
	if fbRes.Info.Status != v1.UpdateAvailable || fbRes.Info.DownloadURL != "https://example.com/Chaka-0.1.1-windows-arm64-portable.zip" {
		t.Fatalf("expected fallback manifest success after rejecting wrong-OS primary feed, got %+v", fbRes.Info)
	}
}

func TestGitHubReleaseWindowsArchSelectionAndConflictGuard(t *testing.T) {
	var dualSrv *httptest.Server
	dualSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"tag_name": "v0.1.1",
			"html_url": "https://example.com/releases/tag/v0.1.1",
			"assets": [
				{"name": "Chaka-0.1.1-windows-arm64-portable.zip", "browser_download_url": "` + dualSrv.URL + `/Chaka-0.1.1-windows-arm64-portable.zip"},
				{"name": "Chaka-0.1.1-windows-amd64-portable.zip", "browser_download_url": "` + dualSrv.URL + `/Chaka-0.1.1-windows-amd64-portable.zip"}
			]
		}`))
	}))
	defer dualSrv.Close()

	c := NewClient()
	armRes := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "windows-arm64", FeedURL: dualSrv.URL})
	if armRes.Info.DownloadURL != dualSrv.URL+"/Chaka-0.1.1-windows-arm64-portable.zip" {
		t.Fatalf("windows-arm64 mismatch: %+v", armRes.Info)
	}
	amdRes := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "windows-amd64", FeedURL: dualSrv.URL})
	if amdRes.Info.DownloadURL != dualSrv.URL+"/Chaka-0.1.1-windows-amd64-portable.zip" {
		t.Fatalf("windows-amd64 mismatch: %+v", amdRes.Info)
	}

	var armOnlySrv *httptest.Server
	armOnlySrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"tag_name": "v0.1.1",
			"html_url": "https://example.com/releases/tag/v0.1.1",
			"assets": [
				{"name": "Chaka-0.1.1-windows-arm64-portable.zip", "browser_download_url": "` + armOnlySrv.URL + `/Chaka-0.1.1-windows-arm64-portable.zip"}
			]
		}`))
	}))
	defer armOnlySrv.Close()

	conflictRes := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "windows-amd64", FeedURL: armOnlySrv.URL})
	if conflictRes.Info.DownloadURL == armOnlySrv.URL+"/Chaka-0.1.1-windows-arm64-portable.zip" {
		t.Fatalf("windows-amd64 must not select arm64 asset: %+v", conflictRes.Info)
	}
	if conflictRes.Info.DownloadURL != "https://example.com/releases/tag/v0.1.1" {
		t.Fatalf("expected release notes URL fallback when only other arch exists on same OS, got %+v", conflictRes.Info)
	}
}

func TestChakaManifestMultiPlatformIsolation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"schema_version": 1,
			"platforms": {
				"darwin-arm64": {
					"latest_version": "0.1.1",
					"download_url": "https://example.com/Chaka-0.1.1-macos-arm64.zip",
					"sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				},
				"android-arm64": {
					"latest_version": "0.1.0",
					"download_url": "https://example.com/Chaka-0.1.0-android-arm64.apk",
					"sha256": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
				}
			}
		}`))
	}))
	defer srv.Close()

	c := NewClient()
	mac := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "darwin-arm64", FeedURL: srv.URL})
	if mac.Info.Status != v1.UpdateAvailable || mac.Info.LatestVersion != "0.1.1" {
		t.Fatalf("unexpected darwin result: %+v", mac.Info)
	}
	and := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "android-arm64", FeedURL: srv.URL})
	if and.Info.Status != v1.UpdateUpToDate || and.Info.LatestVersion != "0.1.0" {
		t.Fatalf("unexpected android result: %+v", and.Info)
	}
	lin := c.Check(context.Background(), CheckRequest{CurrentVersion: "0.1.0", Platform: "linux-amd64", FeedURL: srv.URL})
	if lin.Info.Status != v1.UpdateUnconfigured {
		t.Fatalf("expected unconfigured for linux-amd64, got %+v", lin.Info)
	}
}
