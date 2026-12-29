// Package sub speaks Chaka's native client protocol
// (/sub/<token>/chaka/bootstrap, /chaka/config with ETag/304, /diag/ping)
// with graceful fallback to /sub/<token>/asumi.yaml and zero hardcoded server domains.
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
	DefaultAliasFile = "chaka.yaml"
	ClientVersion    = "0.1.3"
	MihomoUAVersion  = "1.19.36"
)

var (
	subPathRe = regexp.MustCompile(`^/sub/([A-Za-z0-9_-]{8,})(?:/.*)?$`)
	rawTokRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{8,}$`)
	// ErrBootstrapUnavailable signals older panels that do not expose /chaka/bootstrap yet.
	ErrBootstrapUnavailable = errors.New("chaka bootstrap endpoint unavailable")
)

// ParsedSubscription identifies a normalized Chaka server origin and access token.
type ParsedSubscription struct {
	BaseURL     string
	Token       string
	URL         string
	ConfigURL   string
	DiagPingURL string
}

// ClientUpdateMeta holds optional client update metadata advertised by /chaka/bootstrap.
type ClientUpdateMeta struct {
	FeedURL          string   `json:"feedUrl,omitempty"`
	FallbackFeedURLs []string `json:"fallbackFeedUrls,omitempty"`
	LatestVersion    string   `json:"latestVersion,omitempty"`
	MinVersion       string   `json:"minVersion,omitempty"`
	DownloadURL      string   `json:"downloadUrl,omitempty"`
	NotesURL         string   `json:"notesUrl,omitempty"`
}

// BootstrapResult holds structured metadata from GET /sub/<token>/chaka/bootstrap.
type BootstrapResult struct {
	Brand              string
	Service            string
	Code               string
	ExpiresAt          string
	Quota              v1.Quota
	DailyTraffic       []v1.DailyTrafficPoint
	Groups             []v1.NodeGroup
	ConfigURL          string
	ConfigETag         string
	UpdateIntervalSecs int
	DiagPingURL        string
	DelayTestURL       string
	PortalURL          string
	FetchedAtUnix      int64
	APIBase            string
	FallbackBases      []string
	EffectiveBase      string
	ClientUpdate       ClientUpdateMeta
	Announcement       *v1.AnnouncementInfo
}

// ConfigResult holds YAML bytes (or NotModified=true on HTTP 304).
type ConfigResult struct {
	BaseYAML      []byte
	ETag          string
	Quota         v1.Quota
	NotModified   bool
	EffectiveBase string
}

// FetchResult holds legacy /asumi.yaml fallback data.
type FetchResult struct {
	BaseYAML           []byte
	Title              string
	UpdateIntervalSecs int
	Quota              v1.Quota
	Groups             []v1.NodeGroup
	FetchedAtUnix      int64
	EffectiveBase      string
}

// Client talks natively to the bound Chaka backend origin.
type Client struct {
	HTTP            *http.Client
	BaseURLOverride string // for unit tests only; falls back to CHAKA_API_BASE or parsed BaseURL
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

func (c *Client) clientForProxy(proxyURL string) *http.Client {
	if strings.TrimSpace(proxyURL) != "" {
		if pu, err := url.Parse(strings.TrimSpace(proxyURL)); err == nil {
			return &http.Client{
				Timeout: 15 * time.Second,
				Transport: &http.Transport{
					Proxy:                 http.ProxyURL(pu),
					DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
					TLSHandshakeTimeout:   8 * time.Second,
					ResponseHeaderTimeout: 10 * time.Second,
					DisableKeepAlives:     true,
				},
			}
		}
	}
	if c.HTTP != nil {
		return c.HTTP
	}
	return NewClient().HTTP
}

func (c *Client) doWithFallback(req *http.Request, proxyURL string) (*http.Response, error) {
	httpClient := c.clientForProxy(proxyURL)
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
	return strings.TrimRight(strings.TrimSpace(parsedBase), "/")
}

func normalizeBaseURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", fmt.Errorf("missing server address")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid server address %q", raw)
	}
	return fmt.Sprintf("%s://%s", strings.ToLower(u.Scheme), u.Host), nil
}

func isLoopbackHTTP(base string) bool {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// NormalizeMigrationBaseURL validates server-pushed or redirected origins.
// Production origins must use https://; loopback http:// is allowed for local tests.
func NormalizeMigrationBaseURL(raw, currentBase string) (string, bool) {
	norm, err := normalizeBaseURL(raw)
	if err != nil {
		return "", false
	}
	if strings.HasPrefix(norm, "https://") {
		return norm, true
	}
	if isLoopbackHTTP(norm) && isLoopbackHTTP(currentBase) {
		return norm, true
	}
	return "", false
}

func sanitizeFullHTTPSURL(raw, currentBase string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return u.String(), true
	}
	if scheme == "http" && isLoopbackHTTP(fmt.Sprintf("http://%s", u.Host)) && isLoopbackHTTP(currentBase) {
		return u.String(), true
	}
	return "", false
}

func effectiveBaseFromResponse(requestedBase string, resp *http.Response) string {
	if resp == nil || resp.Request == nil || resp.Request.URL == nil {
		return requestedBase
	}
	if !subPathRe.MatchString(resp.Request.URL.Path) {
		return requestedBase
	}
	cand := fmt.Sprintf("%s://%s", strings.ToLower(resp.Request.URL.Scheme), resp.Request.URL.Host)
	if strings.EqualFold(cand, requestedBase) {
		return requestedBase
	}
	if norm, ok := NormalizeMigrationBaseURL(cand, requestedBase); ok {
		return norm
	}
	return requestedBase
}

// UserAgent returns Chaka's identifier including mihomo token so panel UA_TABLE routes cleanly.
func UserAgent() string {
	return fmt.Sprintf("Chaka/%s (%s) mihomo/%s", ClientVersion, runtime.GOOS, MihomoUAVersion)
}

// ParseSubURL accepts:
//   - native deep link: chaka://auth?base=<https://host>&token=<token>
//   - legacy deep link: asumi://bind?base=<https://host>&token=<token>
//   - full subscription URL: https://<host>/sub/<token>(/...)
//   - raw token only when CHAKA_API_BASE is explicitly set in environment (dev/tests)
func ParseSubURL(raw string) (ParsedSubscription, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedSubscription{}, fmt.Errorf("empty access pass")
	}

	envBase := strings.TrimRight(strings.TrimSpace(os.Getenv("CHAKA_API_BASE")), "/")

	if rawTokRe.MatchString(s) {
		if envBase == "" {
			return ParsedSubscription{}, fmt.Errorf("please paste your full personal link (https://.../sub/...) or use one-tap sign-in from your invite page")
		}
		base, err := normalizeBaseURL(envBase)
		if err != nil {
			return ParsedSubscription{}, err
		}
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
		rawBase := strings.TrimSpace(u.Query().Get("base"))
		if rawBase == "" {
			rawBase = envBase
		}
		if rawBase == "" {
			return ParsedSubscription{}, fmt.Errorf("sign-in link is missing server address; open your invite page or paste your full subscription link")
		}
		base, err := normalizeBaseURL(rawBase)
		if err != nil {
			return ParsedSubscription{}, fmt.Errorf("invalid server address in chaka://auth link: %w", err)
		}
		return ParsedSubscription{
			BaseURL: base,
			Token:   tok,
			URL:     fmt.Sprintf("%s/sub/%s/%s", base, tok, DefaultAliasFile),
		}, nil
	}

	if u.Scheme == "asumi" && u.Host == "bind" {
		q := u.Query()
		tok := strings.TrimSpace(q.Get("token"))
		if !rawTokRe.MatchString(tok) {
			return ParsedSubscription{}, fmt.Errorf("invalid token in asumi://bind link")
		}
		rawBase := strings.TrimSpace(q.Get("base"))
		if rawBase == "" {
			rawBase = envBase
		}
		if rawBase == "" {
			return ParsedSubscription{}, fmt.Errorf("sign-in link is missing server address; open your invite page or paste your full subscription link")
		}
		base, err := normalizeBaseURL(rawBase)
		if err != nil {
			return ParsedSubscription{}, fmt.Errorf("invalid server address in asumi://bind link: %w", err)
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
	base := fmt.Sprintf("%s://%s", strings.ToLower(u.Scheme), u.Host)
	tok := m[1]
	return ParsedSubscription{
		BaseURL: base,
		Token:   tok,
		URL:     fmt.Sprintf("%s/sub/%s/%s", base, tok, DefaultAliasFile),
	}, nil
}

// FetchBootstrap calls GET /sub/<token>/chaka/bootstrap for structured account & node metadata.
func (c *Client) FetchBootstrap(ctx context.Context, sub ParsedSubscription) (BootstrapResult, error) {
	return c.FetchBootstrapWithProxy(ctx, sub, "")
}

// FetchBootstrapWithProxy calls GET /sub/<token>/chaka/bootstrap, optionally trying proxyURL first.
func (c *Client) FetchBootstrapWithProxy(ctx context.Context, sub ParsedSubscription, proxyURL string) (BootstrapResult, error) {
	base := c.effectiveBase(sub.BaseURL)
	if base == "" {
		return BootstrapResult{}, fmt.Errorf("missing server address")
	}
	endpoint := fmt.Sprintf("%s/sub/%s/chaka/bootstrap", base, sub.Token)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return BootstrapResult{}, err
	}
	req.Header.Set("User-Agent", UserAgent())

	resp, err := c.doWithFallback(req, proxyURL)
	if err != nil {
		return BootstrapResult{}, fmt.Errorf("bootstrap request failed: %w", err)
	}
	defer resp.Body.Close()

	effective := effectiveBaseFromResponse(base, resp)

	if resp.StatusCode == http.StatusNotFound {
		return BootstrapResult{EffectiveBase: effective}, ErrBootstrapUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		return BootstrapResult{EffectiveBase: effective}, fmt.Errorf("bootstrap returned HTTP %d", resp.StatusCode)
	}

	var payload struct {
		Brand         string   `json:"brand"`
		Service       string   `json:"service"`
		APIBase       string   `json:"api_base"`
		FallbackBases []string `json:"fallback_bases"`
		User          struct {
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
			URL                string `json:"url"`
			ETag               string `json:"etag"`
			UpdateIntervalSecs int    `json:"update_interval_secs"`
		} `json:"config"`
		Diag struct {
			PingURL      string `json:"ping_url"`
			DelayTestURL string `json:"delay_test_url"`
		} `json:"diag"`
		Client struct {
			UpdateFeedURL          string   `json:"update_feed_url"`
			UpdateFallbackFeedURLs []string `json:"update_fallback_feed_urls"`
			LatestVersion          string   `json:"latest_version"`
			MinVersion             string   `json:"min_version"`
			DownloadURL            string   `json:"download_url"`
			NotesURL               string   `json:"notes_url"`
			PortalURL              string   `json:"portal_url"`
		} `json:"client"`
		Runtime struct {
			Brand              string   `json:"brand"`
			Service            string   `json:"service"`
			APIBase            string   `json:"api_base"`
			FallbackBases      []string `json:"fallback_bases"`
			ConfigURL          string   `json:"config_url"`
			UpdateIntervalSecs int      `json:"update_interval_secs"`
			DiagPingURL        string   `json:"diag_ping_url"`
			DelayTestURL       string   `json:"delay_test_url"`
			PortalURL          string   `json:"portal_url"`
			Update             struct {
				FeedURL          string   `json:"feed_url"`
				FallbackFeedURLs []string `json:"fallback_feed_urls"`
				LatestVersion    string   `json:"latest_version"`
				MinVersion       string   `json:"min_version"`
				DownloadURL      string   `json:"download_url"`
				NotesURL         string   `json:"notes_url"`
			} `json:"update"`
			Announcement *rawAnnouncement `json:"announcement"`
		} `json:"runtime"`
		Announcement *rawAnnouncement `json:"announcement"`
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

	rawAPIBase := strings.TrimSpace(payload.Runtime.APIBase)
	if rawAPIBase == "" {
		rawAPIBase = payload.APIBase
	}
	apiBase := ""
	if norm, ok := NormalizeMigrationBaseURL(rawAPIBase, effective); ok {
		apiBase = norm
	}
	seenFB := map[string]struct{}{}
	fallbacks := make([]string, 0, len(payload.FallbackBases)+len(payload.Runtime.FallbackBases))
	for _, rawFB := range append(append([]string(nil), payload.Runtime.FallbackBases...), payload.FallbackBases...) {
		if norm, ok := NormalizeMigrationBaseURL(rawFB, effective); ok {
			key := strings.ToLower(norm)
			if _, exists := seenFB[key]; !exists {
				seenFB[key] = struct{}{}
				fallbacks = append(fallbacks, norm)
			}
		}
	}

	firstNonEmpty := func(vals ...string) string {
		for _, v := range vals {
			if t := strings.TrimSpace(v); t != "" {
				return t
			}
		}
		return ""
	}

	brand := firstNonEmpty(payload.Runtime.Brand, payload.Brand, "Chaka")
	service := firstNonEmpty(payload.Runtime.Service, payload.Service)
	intervalSecs := payload.Runtime.UpdateIntervalSecs
	if intervalSecs <= 0 {
		intervalSecs = payload.Config.UpdateIntervalSecs
	}

	configURL := ""
	if u, ok := sanitizeFullHTTPSURL(firstNonEmpty(payload.Runtime.ConfigURL, payload.Config.URL), effective); ok {
		configURL = u
	}
	diagPingURL := ""
	if u, ok := sanitizeFullHTTPSURL(firstNonEmpty(payload.Runtime.DiagPingURL, payload.Diag.PingURL), effective); ok {
		diagPingURL = u
	}
	delayTestURL := ""
	if u, ok := sanitizeFullHTTPSURL(firstNonEmpty(payload.Runtime.DelayTestURL, payload.Diag.DelayTestURL), effective); ok {
		delayTestURL = u
	}
	portalURL := ""
	if u, ok := sanitizeFullHTTPSURL(firstNonEmpty(payload.Runtime.PortalURL, payload.Client.PortalURL), effective); ok {
		portalURL = u
	}

	clientMeta := ClientUpdateMeta{
		LatestVersion: firstNonEmpty(payload.Runtime.Update.LatestVersion, payload.Client.LatestVersion),
		MinVersion:    firstNonEmpty(payload.Runtime.Update.MinVersion, payload.Client.MinVersion),
	}
	if u, ok := sanitizeFullHTTPSURL(firstNonEmpty(payload.Runtime.Update.FeedURL, payload.Client.UpdateFeedURL), effective); ok {
		clientMeta.FeedURL = u
	}
	if u, ok := sanitizeFullHTTPSURL(firstNonEmpty(payload.Runtime.Update.DownloadURL, payload.Client.DownloadURL), effective); ok {
		clientMeta.DownloadURL = u
	}
	if u, ok := sanitizeFullHTTPSURL(firstNonEmpty(payload.Runtime.Update.NotesURL, payload.Client.NotesURL), effective); ok {
		clientMeta.NotesURL = u
	}
	seenUFB := map[string]struct{}{}
	for _, rawFB := range append(append([]string(nil), payload.Runtime.Update.FallbackFeedURLs...), payload.Client.UpdateFallbackFeedURLs...) {
		if u, ok := sanitizeFullHTTPSURL(rawFB, effective); ok {
			key := strings.ToLower(u)
			if _, exists := seenUFB[key]; !exists && !strings.EqualFold(u, clientMeta.FeedURL) {
				seenUFB[key] = struct{}{}
				clientMeta.FallbackFeedURLs = append(clientMeta.FallbackFeedURLs, u)
			}
		}
	}

	var ann *v1.AnnouncementInfo
	rawAnn := payload.Runtime.Announcement
	if rawAnn == nil {
		rawAnn = payload.Announcement
	}
	if rawAnn != nil {
		ann = normalizeAnnouncement(rawAnn, effective)
	}

	return BootstrapResult{
		Brand:     brand,
		Service:   service,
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
		ConfigURL:          configURL,
		ConfigETag:         payload.Config.ETag,
		UpdateIntervalSecs: intervalSecs,
		DiagPingURL:        diagPingURL,
		DelayTestURL:       delayTestURL,
		PortalURL:          portalURL,
		FetchedAtUnix:      time.Now().Unix(),
		APIBase:            apiBase,
		FallbackBases:      fallbacks,
		EffectiveBase:      effective,
		ClientUpdate:       clientMeta,
		Announcement:       ann,
	}, nil
}

type rawAnnouncement struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Dismissible *bool  `json:"dismissible"`
	Once        *bool  `json:"once"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	ExpiresAt   string `json:"expires_at"`
}

// IsAnnouncementExpired returns true when expiresAt parses as a UTC date/timestamp in the past.
func IsAnnouncementExpired(expiresAt string) bool {
	s := strings.TrimSpace(expiresAt)
	if s == "" {
		return false
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Before(time.Now())
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		endOfDay := t.Add(23*time.Hour + 59*time.Minute + 59*time.Second)
		return endOfDay.Before(time.Now().UTC())
	}
	return false
}

func normalizeAnnouncement(raw *rawAnnouncement, currentBase string) *v1.AnnouncementInfo {
	id := strings.TrimSpace(raw.ID)
	if id == "" {
		return nil
	}
	validURL, ok := sanitizeFullHTTPSURL(raw.URL, currentBase)
	if !ok {
		return nil
	}
	expiresAt := strings.TrimSpace(raw.ExpiresAt)
	if IsAnnouncementExpired(expiresAt) {
		return nil
	}
	dismissible := true
	if raw.Dismissible != nil {
		dismissible = *raw.Dismissible
	}
	once := true
	if raw.Once != nil {
		once = *raw.Once
	}
	w := raw.Width
	if w <= 0 {
		w = 460
	} else if w < 360 {
		w = 360
	} else if w > 720 {
		w = 720
	}
	h := raw.Height
	if h <= 0 {
		h = 540
	} else if h < 340 {
		h = 340
	} else if h > 760 {
		h = 760
	}
	return &v1.AnnouncementInfo{
		ID:          id,
		Title:       strings.TrimSpace(raw.Title),
		URL:         validURL,
		Dismissible: dismissible,
		Once:        once,
		Width:       w,
		Height:      h,
		ExpiresAt:   expiresAt,
	}
}

// FetchConfig calls GET /sub/<token>/chaka/config with optional If-None-Match ETag.
func (c *Client) FetchConfig(ctx context.Context, sub ParsedSubscription, etag string) (ConfigResult, error) {
	return c.FetchConfigWithProxy(ctx, sub, etag, "")
}

// FetchConfigWithProxy calls GET /sub/<token>/chaka/config, optionally trying proxyURL first.
func (c *Client) FetchConfigWithProxy(ctx context.Context, sub ParsedSubscription, etag, proxyURL string) (ConfigResult, error) {
	base := c.effectiveBase(sub.BaseURL)
	endpoint := strings.TrimSpace(sub.ConfigURL)
	if endpoint == "" {
		if base == "" {
			return ConfigResult{}, fmt.Errorf("missing server address")
		}
		endpoint = fmt.Sprintf("%s/sub/%s/chaka/config", base, sub.Token)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ConfigResult{}, err
	}
	req.Header.Set("User-Agent", UserAgent())
	if strings.TrimSpace(etag) != "" {
		req.Header.Set("If-None-Match", strings.TrimSpace(etag))
	}

	resp, err := c.doWithFallback(req, proxyURL)
	if err != nil {
		return ConfigResult{}, fmt.Errorf("fetch config: %w", err)
	}
	defer resp.Body.Close()

	effective := effectiveBaseFromResponse(base, resp)

	if resp.StatusCode == http.StatusNotModified {
		return ConfigResult{
			ETag:          resp.Header.Get("ETag"),
			Quota:         ParseUserInfo(resp.Header.Get("subscription-userinfo")),
			NotModified:   true,
			EffectiveBase: effective,
		}, nil
	}
	if resp.StatusCode == http.StatusUpgradeRequired {
		var bodyErr struct {
			MinVersion string `json:"min_version"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&bodyErr)
		msg := "client update required (HTTP 426)"
		if strings.TrimSpace(bodyErr.MinVersion) != "" {
			msg = fmt.Sprintf("client update required: minimum version %s (HTTP 426)", strings.TrimSpace(bodyErr.MinVersion))
		}
		return ConfigResult{EffectiveBase: effective}, errors.New(msg)
	}
	if resp.StatusCode != http.StatusOK {
		return ConfigResult{EffectiveBase: effective}, fmt.Errorf("config returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return ConfigResult{}, fmt.Errorf("read config body: %w", err)
	}
	return ConfigResult{
		BaseYAML:      body,
		ETag:          resp.Header.Get("ETag"),
		Quota:         ParseUserInfo(resp.Header.Get("subscription-userinfo")),
		EffectiveBase: effective,
	}, nil
}

// Fetch downloads /asumi.yaml directly as fallback for older panels.
func (c *Client) Fetch(ctx context.Context, sub ParsedSubscription) (FetchResult, error) {
	return c.FetchWithProxy(ctx, sub, "")
}

// FetchWithProxy downloads /chaka.yaml directly, optionally trying proxyURL first.
func (c *Client) FetchWithProxy(ctx context.Context, sub ParsedSubscription, proxyURL string) (FetchResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.URL, nil)
	if err != nil {
		return FetchResult{}, err
	}
	req.Header.Set("User-Agent", UserAgent())

	resp, err := c.doWithFallback(req, proxyURL)
	if err != nil {
		return FetchResult{}, fmt.Errorf("fetch subscription: %w", err)
	}
	defer resp.Body.Close()

	effective := effectiveBaseFromResponse(sub.BaseURL, resp)

	if resp.StatusCode != http.StatusOK {
		return FetchResult{EffectiveBase: effective}, fmt.Errorf("subscription returned HTTP %d", resp.StatusCode)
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
		EffectiveBase:      effective,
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
	endpoint := strings.TrimSpace(sub.DiagPingURL)
	if endpoint == "" {
		endpoint = fmt.Sprintf("%s/sub/%s/diag/ping", base, sub.Token)
	}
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
