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
		if !strings.HasSuffix(got.URL, "/sub/"+tc.wantTok+"/asumi.yaml") {
			t.Fatalf("unexpected normalized URL: %s", got.URL)
		}
	}

	if _, err := ParseSubURL("https://cdn.asumi.xyz/panel"); err == nil {
		t.Fatalf("expected error on non-subscription path")
	}
}

func TestFetchAndGroupNodesAndDiag(t *testing.T) {
	yamlBody := `
proxies:
  - { name: "🇺🇸DR-Hysteria2", type: hysteria2 }
  - { name: "🇺🇸DR-REALITY-ENC", type: vless }
  - { name: "🇯🇵DR-Hysteria2", type: hysteria2 }
  - { name: "🇯🇵RS-REALITY-ENC", type: vless }
  - { name: "🇺🇸CF-gRPC-ENC", type: vless }
  - { name: "chaka-ts-home", type: tailscale }
`
	var seenUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/sub/tok123456789/asumi.yaml":
			w.Header().Set("profile-title", base64.StdEncoding.EncodeToString([]byte("asumi")))
			w.Header().Set("profile-update-interval", "24")
			w.Header().Set("subscription-userinfo", "upload=100; download=900; total=214748364800; expire=1800000000")
			_, _ = w.Write([]byte(yamlBody))
		case "/sub/tok123456789/diag/ping":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"client_ip":"103.11.79.132","ip_family":"ipv4","geo":"US","is_exit_ip":true,"server_time_iso":"2026-12-27T14:00:00Z"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient()
	parsed, err := ParseSubURL(srv.URL + "/sub/tok123456789")
	if err != nil {
		t.Fatalf("ParseSubURL failed: %v", err)
	}

	res, err := client.Fetch(context.Background(), parsed)
	if err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	if !strings.Contains(seenUA, "mihomo/") {
		t.Fatalf("expected mihomo token in User-Agent, got %q", seenUA)
	}
	if res.Title != "asumi" || res.UpdateIntervalSecs != 86400 {
		t.Fatalf("unexpected meta: title=%q interval=%d", res.Title, res.UpdateIntervalSecs)
	}
	if res.Quota.UploadBytes != 100 || res.Quota.DownloadBytes != 900 || res.Quota.TotalBytes != 214748364800 {
		t.Fatalf("unexpected quota: %+v", res.Quota)
	}
	if len(res.Groups) != 4 {
		t.Fatalf("expected 4 catalog groups (embedded ts excluded), got %+v", res.Groups)
	}

	diag := client.PingDiag(context.Background(), parsed)
	if !diag.OK || !diag.IsExitIP || diag.ClientIP != "103.11.79.132" {
		t.Fatalf("unexpected diag result: %+v", diag)
	}
}
