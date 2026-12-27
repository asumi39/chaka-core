// Package sub handles cdn.asumi.xyz subscription parsing, quota headers,
// node grouping, and lightweight /diag/ping checks.
package sub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

const (
	DefaultBaseURL   = "https://cdn.asumi.xyz"
	DefaultAliasFile = "asumi.yaml"
	ClientVersion    = "0.1.0"
	MihomoUAVersion  = "1.19.36"
)

var (
	subPathRe = regexp.MustCompile(`^/sub/([A-Za-z0-9_-]{8,})(?:/[^/]+)?$`)
	rawTokRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{8,}$`)
)

// ParsedSubscription identifies a normalized subscription target.
type ParsedSubscription struct {
	BaseURL string
	Token   string
	URL     string
}

// FetchResult holds the downloaded base YAML and parsed metadata headers.
type FetchResult struct {
	BaseYAML           []byte
	Title              string
	UpdateIntervalSecs int
	Quota              v1.Quota
	Groups             []v1.NodeGroup
	FetchedAtUnix      int64
}

// Client talks to cdn.asumi.xyz subscription and diagnostic endpoints.
type Client struct {
	HTTP *http.Client
}

// NewClient creates a subscription client with sensible timeouts.
func NewClient() *Client {
	return &Client{
		HTTP: &http.Client{Timeout: 15 * time.Second},
	}
}

// UserAgent returns Chaka's identifier including mihomo token so panel UA_TABLE routes to Clash YAML.
func UserAgent() string {
	return fmt.Sprintf("Chaka/%s (%s) mihomo/%s", ClientVersion, runtime.GOOS, MihomoUAVersion)
}

// ParseSubURL accepts:
//   - full subscription URL: https://cdn.asumi.xyz/sub/<token> or .../asumi.yaml
//   - deep link: asumi://bind?base=https://cdn.asumi.xyz&token=<token>
//   - raw token: <token> (uses DefaultBaseURL)
func ParseSubURL(raw string) (ParsedSubscription, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedSubscription{}, fmt.Errorf("empty subscription input")
	}

	if rawTokRe.MatchString(s) {
		base := DefaultBaseURL
		return ParsedSubscription{
			BaseURL: base,
			Token:   s,
			URL:     fmt.Sprintf("%s/sub/%s/%s", base, s, DefaultAliasFile),
		}, nil
	}

	u, err := url.Parse(s)
	if err != nil {
		return ParsedSubscription{}, fmt.Errorf("invalid subscription URL: %w", err)
	}

	if u.Scheme == "asumi" && u.Host == "bind" {
		q := u.Query()
		base := strings.TrimRight(strings.TrimSpace(q.Get("base")), "/")
		if base == "" {
			base = DefaultBaseURL
		}
		tok := strings.TrimSpace(q.Get("token"))
		if !rawTokRe.MatchString(tok) {
			return ParsedSubscription{}, fmt.Errorf("invalid token in asumi://bind link")
		}
		return ParsedSubscription{
			BaseURL: base,
			Token:   tok,
			URL:     fmt.Sprintf("%s/sub/%s/%s", base, tok, DefaultAliasFile),
		}, nil
	}

	if u.Scheme != "http" && u.Scheme != "https" {
		return ParsedSubscription{}, fmt.Errorf("unsupported URL scheme: %s", u.Scheme)
	}
	m := subPathRe.FindStringSubmatch(u.Path)
	if m == nil {
		return ParsedSubscription{}, fmt.Errorf("URL path does not match /sub/<token>")
	}
	base := fmt.Sprintf("%s://%s", u.Scheme, u.Host)
	tok := m[1]
	return ParsedSubscription{
		BaseURL: base,
		Token:   tok,
		URL:     fmt.Sprintf("%s/sub/%s/%s", base, tok, DefaultAliasFile),
	}, nil
}

// Fetch downloads asumi.yaml and extracts subscription-userinfo / profile metadata.
func (c *Client) Fetch(ctx context.Context, sub ParsedSubscription) (FetchResult, error) {
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.URL, nil)
	if err != nil {
		return FetchResult{}, err
	}
	req.Header.Set("User-Agent", UserAgent())

	resp, err := httpClient.Do(req)
	if err != nil {
		return FetchResult{}, fmt.Errorf("fetch subscription: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return FetchResult{}, fmt.Errorf("subscription returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return FetchResult{}, fmt.Errorf("read subscription body: %w", err)
	}

	groups, err := GroupNodes(body)
	if err != nil {
		return FetchResult{}, err
	}

	intervalHours, _ := strconv.Atoi(strings.TrimSpace(resp.Header.Get("profile-update-interval")))
	return FetchResult{
		BaseYAML:           body,
		Title:              decodeProfileTitle(resp.Header.Get("profile-title")),
		UpdateIntervalSecs: intervalHours * 3600,
		Quota:              ParseUserInfo(resp.Header.Get("subscription-userinfo")),
		Groups:             groups,
		FetchedAtUnix:      time.Now().Unix(),
	}, nil
}

// ParseUserInfo parses Clash-style "upload=N; download=N; total=N; expire=N".
func ParseUserInfo(header string) v1.Quota {
	var q v1.Quota
	for _, part := range strings.Split(header, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(kv[0]))
		val, err := strconv.ParseInt(strings.TrimSpace(kv[1]), 10, 64)
		if err != nil {
			continue
		}
		switch key {
		case "upload":
			q.UploadBytes = val
		case "download":
			q.DownloadBytes = val
		case "total":
			q.TotalBytes = val
		case "expire":
			q.ExpireUnix = val
		}
	}
	return q
}

func decodeProfileTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "base64:") {
		s = strings.TrimSpace(s[7:])
	}
	if dec, err := base64.StdEncoding.DecodeString(s); err == nil && len(dec) > 0 {
		return string(dec)
	}
	return s
}

// GroupNodes extracts proxy names from Clash YAML and organizes them by Asumi catalog tier.
func GroupNodes(yamlBytes []byte) ([]v1.NodeGroup, error) {
	var doc struct {
		Proxies []struct {
			Name string `yaml:"name"`
			Type string `yaml:"type"`
		} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(yamlBytes, &doc); err != nil {
		return nil, fmt.Errorf("parse proxies from yaml: %w", err)
	}

	buckets := map[string][]v1.NodeItem{
		"us_direct":      {},
		"jp_direct":      {},
		"jp_residential": {},
		"cf_relay":       {},
		"other":          {},
	}

	for _, p := range doc.Proxies {
		name := strings.TrimSpace(p.Name)
		if name == "" || strings.EqualFold(p.Type, "tailscale") {
			continue
		}
		item := v1.NodeItem{Name: name}
		switch {
		case strings.Contains(name, "🇺🇸") && strings.Contains(name, "DR-"):
			buckets["us_direct"] = append(buckets["us_direct"], item)
		case strings.Contains(name, "🇯🇵") && strings.Contains(name, "DR-"):
			buckets["jp_direct"] = append(buckets["jp_direct"], item)
		case strings.Contains(name, "🇯🇵") && strings.Contains(name, "RS-"):
			buckets["jp_residential"] = append(buckets["jp_residential"], item)
		case strings.Contains(name, "CF-"):
			buckets["cf_relay"] = append(buckets["cf_relay"], item)
		default:
			buckets["other"] = append(buckets["other"], item)
		}
	}

	order := []struct {
		id    string
		label string
	}{
		{"us_direct", "US Direct"},
		{"jp_direct", "JP Direct"},
		{"jp_residential", "JP Residential"},
		{"cf_relay", "CF Relay"},
		{"other", "Other"},
	}

	groups := make([]v1.NodeGroup, 0, len(order))
	for _, entry := range order {
		if nodes := buckets[entry.id]; len(nodes) > 0 {
			groups = append(groups, v1.NodeGroup{
				ID:    entry.id,
				Label: entry.label,
				Nodes: nodes,
			})
		}
	}
	return groups, nil
}

// PingDiag calls /sub/<token>/diag/ping and returns RTT and observed exit metadata.
func (c *Client) PingDiag(ctx context.Context, sub ParsedSubscription) v1.DiagResult {
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	endpoint := fmt.Sprintf("%s/sub/%s/diag/ping", strings.TrimRight(sub.BaseURL, "/"), sub.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return v1.DiagResult{OK: false, ErrorMessage: err.Error()}
	}
	req.Header.Set("User-Agent", UserAgent())

	start := time.Now()
	resp, err := httpClient.Do(req)
	rtt := time.Since(start).Milliseconds()
	if err != nil {
		return v1.DiagResult{OK: false, RTTMs: rtt, ErrorMessage: err.Error()}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return v1.DiagResult{OK: false, RTTMs: rtt, ErrorMessage: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	var payload struct {
		OK            bool   `json:"ok"`
		ClientIP      string `json:"client_ip"`
		IPFamily      string `json:"ip_family"`
		Geo           string `json:"geo"`
		IsExitIP      bool   `json:"is_exit_ip"`
		ServerTimeISO string `json:"server_time_iso"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return v1.DiagResult{OK: false, RTTMs: rtt, ErrorMessage: err.Error()}
	}
	return v1.DiagResult{
		OK:         payload.OK,
		RTTMs:      rtt,
		ClientIP:   payload.ClientIP,
		IPFamily:   payload.IPFamily,
		Geo:        payload.Geo,
		IsExitIP:   payload.IsExitIP,
		ServerTime: payload.ServerTimeISO,
	}
}
