// Package sub speaks Chaka's native cdn.asumi.xyz client protocol
// (/sub/<token>/chaka/bootstrap, /chaka/config with ETag/304, /diag/ping)
// with graceful fallback to /sub/<token>/asumi.yaml.
package sub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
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
	DefaultAliasFile = "chaka.yaml"
	ClientVersion    = "0.2.0"
	MihomoUAVersion  = "1.19.36"
)

var (
	subPathRe = regexp.MustCompile(`^/sub/([A-Za-z0-9_-]{8,})(?:/.*)?$`)
	rawTokRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{8,}$`)
	// ErrBootstrapUnavailable signals older panels that do not expose /chaka/bootstrap yet.
	ErrBootstrapUnavailable = errors.New("chaka bootstrap endpoint unavailable")
)

// ParsedSubscription identifies a normalized cdn.asumi.xyz access token.
type ParsedSubscription struct {
	BaseURL string
	Token   string
	URL     string
}

// BootstrapResult holds structured metadata from GET /sub/<token>/chaka/bootstrap.
type BootstrapResult struct {
	Code               string
	ExpiresAt          string
	Quota              v1.Quota
	DailyTraffic       []v1.DailyTrafficPoint
	Groups             []v1.NodeGroup
	ConfigETag         string
	UpdateIntervalSecs int
	FetchedAtUnix      int64
}

// ConfigResult holds YAML bytes (or NotModified=true on HTTP 304).
type ConfigResult struct {
	BaseYAML    []byte
	ETag        string
	Quota       v1.Quota
	NotModified bool
}

// FetchResult holds legacy /asumi.yaml fallback data.
type FetchResult struct {
	BaseYAML           []byte
	Title              string
	UpdateIntervalSecs int
	Quota              v1.Quota
	Groups             []v1.NodeGroup
	FetchedAtUnix      int64
}

// Client talks natively to cdn.asumi.xyz (no custom server URL in UI).
type Client struct {
	HTTP            *http.Client
	BaseURLOverride string // for unit tests only; falls back to CHAKA_API_BASE or DefaultBaseURL
}

// NewClient creates a native Chaka backend client with explicit transport timeouts.
func NewClient() *Client {
	return &Client{
		HTTP: &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSHandshakeTimeout:   8 * time.Second,
				ResponseHeaderTimeout: 10 * time.Second,
				IdleConnTimeout:       30 * time.Second,
				MaxIdleConnsPerHost:   4,
			},
		},
	}
}

func (c *Client) doWithDirectFallback(req *http.Request) (*http.Response, error) {
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = NewClient().HTTP
	}
	resp, err := httpClient.Do(req)
	if err == nil {
		return resp, nil
	}
	if req.Context().Err() != nil {
		return nil, err
	}
	select {
	case <-time.After(300 * time.Millisecond):
	case <-req.Context().Done():
		return nil, err
	}
	directTransport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
		DisableKeepAlives:     true,
	}
	directClient := &http.Client{
		Timeout:   15 * time.Second,
		Transport: directTransport,
	}
	retryReq := req.Clone(req.Context())
	retryResp, retryErr := directClient.Do(retryReq)
	if retryErr != nil {
		return nil, err
	}
	return retryResp, nil
}

func (c *Client) effectiveBase(parsedBase string) string {
	if strings.TrimSpace(c.BaseURLOverride) != "" {
		return strings.TrimRight(strings.TrimSpace(c.BaseURLOverride), "/")
	}
	if env := strings.TrimSpace(os.Getenv("CHAKA_API_BASE")); env != "" {
		return strings.TrimRight(env, "/")
	}
	if strings.TrimSpace(parsedBase) != "" {
		return strings.TrimRight(strings.TrimSpace(parsedBase), "/")
	}
	return DefaultBaseURL
}

// UserAgent returns Chaka's identifier including mihomo token so panel UA_TABLE routes cleanly.
func UserAgent() string {
	return fmt.Sprintf("Chaka/%s (%s) mihomo/%s", ClientVersion, runtime.GOOS, MihomoUAVersion)
}

// ParseSubURL accepts:
//   - native deep link: chaka://auth?token=<token>
//   - legacy deep link: asumi://bind?base=...&token=<token>
//   - cdn.asumi.xyz URL: https://cdn.asumi.xyz/sub/<token>(/...)
//   - raw personal access pass: <token>
func ParseSubURL(raw string) (ParsedSubscription, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedSubscription{}, fmt.Errorf("empty access pass")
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
		return ParsedSubscription{}, fmt.Errorf("invalid access pass: %w", err)
	}

	if u.Scheme == "chaka" && u.Host == "auth" {
		tok := strings.TrimSpace(u.Query().Get("token"))
		if !rawTokRe.MatchString(tok) {
			return ParsedSubscription{}, fmt.Errorf("invalid token in chaka://auth link")
		}
		base := DefaultBaseURL
		return ParsedSubscription{
			BaseURL: base,
			Token:   tok,
			URL:     fmt.Sprintf("%s/sub/%s/%s", base, tok, DefaultAliasFile),
		}, nil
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

// FetchBootstrap calls GET /sub/<token>/chaka/bootstrap for structured account & node metadata.
func (c *Client) FetchBootstrap(ctx context.Context, sub ParsedSubscription) (BootstrapResult, error) {
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	base := c.effectiveBase(sub.BaseURL)
	endpoint := fmt.Sprintf("%s/sub/%s/chaka/bootstrap", base, sub.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return BootstrapResult{}, err
	}
	req.Header.Set("User-Agent", UserAgent())

	resp, err := c.doWithDirectFallback(req)
	if err != nil {
		return BootstrapResult{}, fmt.Errorf("bootstrap request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return BootstrapResult{}, ErrBootstrapUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		return BootstrapResult{}, fmt.Errorf("bootstrap returned HTTP %d", resp.StatusCode)
	}

	var payload struct {
		User struct {
			Code      string `json:"code"`
			ExpiresAt string `json:"expires_at"`
			Quota     struct {
				UploadBytes   int64 `json:"upload_bytes"`
				DownloadBytes int64 `json:"download_bytes"`
				TotalBytes    int64 `json:"total_bytes"`
				ExpireUnix    int64 `json:"expire_unix"`
			} `json:"quota"`
			DailyTraffic []struct {
				Day           string `json:"day"`
				UploadBytes   int64  `json:"upload_bytes"`
				DownloadBytes int64  `json:"download_bytes"`
			} `json:"daily_traffic"`
		} `json:"user"`
		Nodes []struct {
			Name       string `json:"name"`
			Region     string `json:"region"`
			RegionFlag string `json:"region_flag"`
			Tier       string `json:"tier"`
			Protocol   string `json:"protocol"`
			Title      string `json:"title"`
			Subtitle   string `json:"subtitle"`
			Encrypted  bool   `json:"encrypted"`
		} `json:"nodes"`
		Config struct {
			ETag               string `json:"etag"`
			UpdateIntervalSecs int    `json:"update_interval_secs"`
		} `json:"config"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return BootstrapResult{}, fmt.Errorf("decode bootstrap JSON: %w", err)
	}

	daily := make([]v1.DailyTrafficPoint, 0, len(payload.User.DailyTraffic))
	for _, pt := range payload.User.DailyTraffic {
		daily = append(daily, v1.DailyTrafficPoint{
			Day:           pt.Day,
			UploadBytes:   pt.UploadBytes,
			DownloadBytes: pt.DownloadBytes,
		})
	}

	items := make([]v1.NodeItem, 0, len(payload.Nodes))
	for _, n := range payload.Nodes {
		items = append(items, v1.NodeItem{
			Name:       n.Name,
			Title:      n.Title,
			Subtitle:   n.Subtitle,
			Region:     n.Region,
			RegionFlag: n.RegionFlag,
			Tier:       n.Tier,
			Protocol:   n.Protocol,
			Encrypted:  n.Encrypted,
		})
	}

	return BootstrapResult{
		Code:      payload.User.Code,
		ExpiresAt: payload.User.ExpiresAt,
		Quota: v1.Quota{
			UploadBytes:   payload.User.Quota.UploadBytes,
			DownloadBytes: payload.User.Quota.DownloadBytes,
			TotalBytes:    payload.User.Quota.TotalBytes,
			ExpireUnix:    payload.User.Quota.ExpireUnix,
		},
		DailyTraffic:       daily,
		Groups:             GroupStructuredNodes(items),
		ConfigETag:         payload.Config.ETag,
		UpdateIntervalSecs: payload.Config.UpdateIntervalSecs,
		FetchedAtUnix:      time.Now().Unix(),
	}, nil
}

// FetchConfig calls GET /sub/<token>/chaka/config with optional If-None-Match ETag.
func (c *Client) FetchConfig(ctx context.Context, sub ParsedSubscription, etag string) (ConfigResult, error) {
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	base := c.effectiveBase(sub.BaseURL)
	endpoint := fmt.Sprintf("%s/sub/%s/chaka/config", base, sub.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ConfigResult{}, err
	}
	req.Header.Set("User-Agent", UserAgent())
	if strings.TrimSpace(etag) != "" {
		req.Header.Set("If-None-Match", strings.TrimSpace(etag))
	}

	resp, err := c.doWithDirectFallback(req)
	if err != nil {
		return ConfigResult{}, fmt.Errorf("fetch config: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return ConfigResult{
			ETag:        resp.Header.Get("ETag"),
			Quota:       ParseUserInfo(resp.Header.Get("subscription-userinfo")),
			NotModified: true,
		}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return ConfigResult{}, fmt.Errorf("config returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return ConfigResult{}, fmt.Errorf("read config body: %w", err)
	}
	return ConfigResult{
		BaseYAML: body,
		ETag:     resp.Header.Get("ETag"),
		Quota:    ParseUserInfo(resp.Header.Get("subscription-userinfo")),
	}, nil
}

// Fetch downloads /asumi.yaml directly as fallback for older panels.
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

	resp, err := c.doWithDirectFallback(req)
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

// GroupStructuredNodes arranges backend-supplied NodeItems using structured region & tier fields.
func GroupStructuredNodes(items []v1.NodeItem) []v1.NodeGroup {
	buckets := map[string][]v1.NodeItem{
		"us_direct":      {},
		"jp_direct":      {},
		"jp_residential": {},
		"cf_relay":       {},
		"other":          {},
	}
	for _, item := range items {
		switch {
		case item.Region == "us" && item.Tier == "direct":
			buckets["us_direct"] = append(buckets["us_direct"], item)
		case item.Region == "jp" && item.Tier == "direct":
			buckets["jp_direct"] = append(buckets["jp_direct"], item)
		case item.Region == "jp" && item.Tier == "residential":
			buckets["jp_residential"] = append(buckets["jp_residential"], item)
		case item.Tier == "cdn":
			buckets["cf_relay"] = append(buckets["cf_relay"], item)
		default:
			buckets["other"] = append(buckets["other"], item)
		}
	}
	order := []struct {
		id    string
		label string
	}{
		{"us_direct", "United States"},
		{"jp_direct", "Japan"},
		{"jp_residential", "Japan Residential"},
		{"cf_relay", "CDN Relay"},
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
	return groups
}

// GroupNodes extracts proxy names from fallback Clash YAML and assigns clean titles.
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
	items := make([]v1.NodeItem, 0, len(doc.Proxies))
	for _, p := range doc.Proxies {
		name := strings.TrimSpace(p.Name)
		if name == "" || strings.EqualFold(p.Type, "tailscale") {
			continue
		}
		item := v1.NodeItem{Name: name, Title: name, Region: "us", Tier: "direct"}
		switch {
		case strings.Contains(name, "🇺🇸") && strings.Contains(name, "DR-"):
			item.Region, item.RegionFlag, item.Tier = "us", "🇺🇸", "direct"
		case strings.Contains(name, "🇯🇵") && strings.Contains(name, "DR-"):
			item.Region, item.RegionFlag, item.Tier = "jp", "🇯🇵", "direct"
		case strings.Contains(name, "🇯🇵") && strings.Contains(name, "RS-"):
			item.Region, item.RegionFlag, item.Tier = "jp", "🇯🇵", "residential"
		case strings.Contains(name, "CF-"):
			item.Region, item.RegionFlag, item.Tier = "us", "🇺🇸", "cdn"
		default:
			item.Region, item.Tier = "other", "other"
		}
		items = append(items, item)
	}
	return GroupStructuredNodes(items), nil
}

// PingDiag calls /sub/<token>/diag/ping directly and returns RTT and observed exit metadata.
func (c *Client) PingDiag(ctx context.Context, sub ParsedSubscription) v1.DiagResult {
	return c.PingDiagWithProxy(ctx, sub, "")
}

// PingDiagWithProxy calls /sub/<token>/diag/ping, optionally routing through a local proxy URL
// so System Proxy mode verifies the real proxy exit IP.
func (c *Client) PingDiagWithProxy(ctx context.Context, sub ParsedSubscription, proxyURL string) v1.DiagResult {
	httpClient := c.HTTP
	if proxyURL != "" {
		if pu, err := url.Parse(proxyURL); err == nil {
			httpClient = &http.Client{
				Timeout: 12 * time.Second,
				Transport: &http.Transport{
					Proxy:                 http.ProxyURL(pu),
					DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
					TLSHandshakeTimeout:   8 * time.Second,
					ResponseHeaderTimeout: 10 * time.Second,
					DisableKeepAlives:     true,
				},
			}
		}
	} else if httpClient == nil {
		httpClient = NewClient().HTTP
	}
	base := c.effectiveBase(sub.BaseURL)
	endpoint := fmt.Sprintf("%s/sub/%s/diag/ping", base, sub.Token)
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
