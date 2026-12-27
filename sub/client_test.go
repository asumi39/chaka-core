package sub

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseSubURLVariants(t *testing.T) {
	tok := "abc123def456"
	cases := []struct {
		input    string
		wantBase string
		wantTok  string
	}{
		{tok, DefaultBaseURL, tok},
		{"chaka://auth?token=" + tok, DefaultBaseURL, tok},
		{"https://cdn.asumi.xyz/sub/" + tok, "https://cdn.asumi.xyz", tok},
		{"https://cdn.asumi.xyz/sub/" + tok + "/asumi.yaml", "https://cdn.asumi.xyz", tok},
		{"asumi://bind?base=https://cdn.asumi.xyz&token=" + tok, "https://cdn.asumi.xyz", tok},
	}

	for _, tc := range cases {
		got, err := ParseSubURL(tc.input)
		if err != nil {
			t.Fatalf("ParseSubURL(%q) error: %v", tc.input, err)
		}
		if got.BaseURL != tc.wantBase || got.Token != tc.wantTok {
			t.Fatalf("ParseSubURL(%q) = %+v", tc.input, got)
		}
		if !strings.HasSuffix(got.URL, "/sub/"+tc.wantTok+"/chaka.yaml") {
			t.Fatalf("unexpected normalized URL: %s", got.URL)
		}
	}

	if _, err := ParseSubURL("https://cdn.asumi.xyz/panel"); err == nil {
		t.Fatalf("expected error on non-subscription path")
	}
}

func TestNativeBootstrapAndConfigETag(t *testing.T) {
	const etag = `"deadbeef01234567"`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub/tok123456789/chaka/bootstrap":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"api_version": "1.0",
				"service": "cdn.asumi.xyz",
				"user": {
					"code": "alice",
					"expires_at": "2027-01-01",
					"quota": {"upload_bytes": 100, "download_bytes": 900, "total_bytes": 214748364800, "expire_unix": 1800000000},
					"daily_traffic": [{"day": "2026-12-27", "upload_bytes": 50, "download_bytes": 450}]
				},
				"nodes": [
					{"name": "🇺🇸DR-Hysteria2", "region": "us", "region_flag": "🇺🇸", "tier": "direct", "protocol": "hysteria2", "title": "Hysteria2", "subtitle": "Fast UDP", "encrypted": false},
					{"name": "🇯🇵RS-REALITY-ENC", "region": "jp", "region_flag": "🇯🇵", "tier": "residential", "protocol": "vless-reality", "title": "REALITY", "subtitle": "TLS Camouflage · PQC", "encrypted": true}
				],
				"config": {"etag": "\"deadbeef01234567\"", "update_interval_secs": 86400}
			}`))
		case "/sub/tok123456789/chaka/config":
			w.Header().Set("ETag", etag)
			w.Header().Set("subscription-userinfo", "upload=100; download=900; total=214748364800; expire=1800000000")
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write([]byte("proxies:\n  - { name: \"🇺🇸DR-Hysteria2\", type: hysteria2 }\n"))
		case "/sub/tok123456789/diag/ping":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"client_ip":"103.11.79.132","ip_family":"ipv4","geo":"US","is_exit_ip":true,"server_time_iso":"2026-12-27T14:00:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient()
	client.BaseURLOverride = srv.URL
	parsed, err := ParseSubURL("chaka://auth?token=tok123456789")
	if err != nil {
		t.Fatalf("ParseSubURL failed: %v", err)
	}

	boot, err := client.FetchBootstrap(context.Background(), parsed)
	if err != nil {
		t.Fatalf("FetchBootstrap failed: %v", err)
	}
	if boot.Code != "alice" || boot.ExpiresAt != "2027-01-01" || len(boot.DailyTraffic) != 1 {
		t.Fatalf("unexpected bootstrap user: %+v", boot)
	}
	if len(boot.Groups) != 2 || boot.Groups[1].Nodes[0].Title != "REALITY" || !boot.Groups[1].Nodes[0].Encrypted {
		t.Fatalf("unexpected structured groups: %+v", boot.Groups)
	}

	cfg1, err := client.FetchConfig(context.Background(), parsed, "")
	if err != nil || cfg1.NotModified || cfg1.ETag != etag {
		t.Fatalf("expected 200 config with etag, got %+v err=%v", cfg1, err)
	}
	cfg2, err := client.FetchConfig(context.Background(), parsed, etag)
	if err != nil || !cfg2.NotModified {
		t.Fatalf("expected 304 NotModified on matching etag, got %+v err=%v", cfg2, err)
	}

	diag := client.PingDiag(context.Background(), parsed)
	if !diag.OK || !diag.IsExitIP {
		t.Fatalf("unexpected diag result: %+v", diag)
	}
}

func TestLegacyFetchFallback(t *testing.T) {
	yamlBody := `
proxies:
  - { name: "🇺🇸DR-Hysteria2", type: hysteria2 }
  - { name: "🇯🇵DR-Hysteria2", type: hysteria2 }
`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("profile-title", base64.StdEncoding.EncodeToString([]byte("Chaka")))
		w.Header().Set("profile-update-interval", "24")
		w.Header().Set("subscription-userinfo", "upload=1; download=2; total=100; expire=0")
		_, _ = w.Write([]byte(yamlBody))
	}))
	defer srv.Close()

	client := NewClient()
	parsed, _ := ParseSubURL(srv.URL + "/sub/tok123456789")
	res, err := client.Fetch(context.Background(), parsed)
	if err != nil || res.Title != "Chaka" || len(res.Groups) != 2 {
		t.Fatalf("legacy fallback failed: res=%+v err=%v", res, err)
	}
}
