package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"time"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

const (
	maxManifestBytes = 1 << 20
	maxNotesRunes    = 1200
)

var minVersionMarkerRe = regexp.MustCompile(`(?i)(?:<!--\s*)?chaka-min-version\s*:\s*v?([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:-[0-9A-Za-z.-]+)?)(?:\s*-->)?`)

// ValidateHTTPSURL requires https:// with a non-empty host, optionally permitting
// loopback http:// (127.0.0.1, localhost, ::1) for local tests.
func ValidateHTTPSURL(raw string, allowLoopbackHTTP bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("empty URL")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid URL %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return u.String(), nil
	}
	if allowLoopbackHTTP && scheme == "http" && isLoopbackHost(u.Hostname()) {
		return u.String(), nil
	}
	return "", fmt.Errorf("update URL must use https://")
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func isLoopbackHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname())
}

// CheckRequest configures a single update check pass.
type CheckRequest struct {
	CurrentVersion      string
	Platform            string
	FeedURL             string
	FallbackFeedURLs    []string
	Source              string // backend | inline | none
	AutoCheck           bool
	ProxyURL            string
	InlineLatestVersion string
	InlineMinVersion    string
	InlineDownloadURL   string
	InlineNotesURL      string
}

// CheckResult holds the computed UpdateInfo plus any safe feed migration metadata.
type CheckResult struct {
	Info             v1.UpdateInfo
	MigratedFeedURL  string
	FallbackFeedURLs []string
}

// Client fetches and evaluates Chaka update manifests and GitHub Releases JSON.
type Client struct {
	HTTP *http.Client
}

// NewClient constructs an update checker client with explicit timeouts.
func NewClient() *Client {
	return &Client{
		HTTP: &http.Client{
			Timeout: 12 * time.Second,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSHandshakeTimeout:   8 * time.Second,
				ResponseHeaderTimeout: 10 * time.Second,
				IdleConnTimeout:       30 * time.Second,
				MaxIdleConnsPerHost:   2,
			},
		},
	}
}

func (c *Client) clientForProxy(proxyURL string) *http.Client {
	if strings.TrimSpace(proxyURL) != "" {
		if pu, err := url.Parse(strings.TrimSpace(proxyURL)); err == nil {
			return &http.Client{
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
	case <-time.After(250 * time.Millisecond):
	case <-req.Context().Done():
		return nil, err
	}
	directClient := &http.Client{
		Timeout: 12 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			DisableKeepAlives:     true,
		},
	}
	retryResp, retryErr := directClient.Do(req.Clone(req.Context()))
	if retryErr != nil {
		return nil, err
	}
	return retryResp, nil
}

type parsedManifest struct {
	latestVersion string
	minVersion    string
	downloadURL   string
	assetName     string
	shaSumsURL    string
	notesURL      string
	releaseNotes  string
	sha256        string
	feedURL       string
	fallbacks     []string
}

type platformEntry struct {
	LatestVersion string `json:"latest_version"`
	MinVersion    string `json:"min_version"`
	DownloadURL   string `json:"download_url"`
	NotesURL      string `json:"notes_url"`
	ReleaseNotes  string `json:"release_notes"`
	SHA256        string `json:"sha256"`
}

type manifestPayload struct {
	SchemaVersion    int                      `json:"schema_version"`
	LatestVersion    string                   `json:"latest_version"`
	MinVersion       string                   `json:"min_version"`
	DownloadURL      string                   `json:"download_url"`
	NotesURL         string                   `json:"notes_url"`
	ReleaseNotes     string                   `json:"release_notes"`
	SHA256           string                   `json:"sha256"`
	FeedURL          string                   `json:"feed_url"`
	FallbackFeedURLs []string                 `json:"fallback_feed_urls"`
	Platforms        map[string]platformEntry `json:"platforms"`

	// GitHub Releases Latest API fields
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
	Body    string `json:"body"`
	Assets  []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

func (c *Client) fetchManifest(ctx context.Context, feedURL, platform, userAgent, proxyURL string) (parsedManifest, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return parsedManifest{}, "", false, err
	}
	req.Header.Set("Accept", "application/json")
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}

	resp, err := c.doWithFallback(req, proxyURL)
	if err != nil {
		return parsedManifest{}, "", false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return parsedManifest{}, "", false, fmt.Errorf("update feed returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes))
	if err != nil {
		return parsedManifest{}, "", false, fmt.Errorf("read update manifest: %w", err)
	}

	effectiveURL := feedURL
	redirected := false
	allowLoopback := isLoopbackHTTPURL(feedURL)
	if resp.Request != nil && resp.Request.URL != nil {
		cand := resp.Request.URL.String()
		if cand != "" && cand != feedURL {
			if valid, vErr := ValidateHTTPSURL(cand, allowLoopback); vErr == nil {
				effectiveURL = valid
				redirected = true
			}
		}
	}

	pm, err := decodeManifest(body, platform, allowLoopback)
	if err != nil {
		return parsedManifest{}, "", false, err
	}
	if pm.sha256 == "" && pm.shaSumsURL != "" && pm.assetName != "" {
		if sha := c.fetchSHA256FromSums(ctx, pm.shaSumsURL, pm.assetName, userAgent, proxyURL); sha != "" {
			pm.sha256 = sha
		}
	}
	return pm, effectiveURL, redirected, nil
}

func decodeManifest(raw []byte, platform string, allowLoopbackHTTP bool) (parsedManifest, error) {
	var p manifestPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return parsedManifest{}, fmt.Errorf("decode update JSON: %w", err)
	}

	if strings.TrimSpace(p.TagName) != "" && strings.TrimSpace(p.LatestVersion) == "" {
		// GitHub Releases Latest API format
		pm := parsedManifest{
			latestVersion: strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(p.TagName), "v"), "V"),
			releaseNotes:  truncateNotes(p.Body),
		}
		if m := minVersionMarkerRe.FindStringSubmatch(p.Body); len(m) == 2 {
			pm.minVersion = strings.TrimSpace(m[1])
		}
		if valid, err := ValidateHTTPSURL(p.HTMLURL, allowLoopbackHTTP); err == nil {
			pm.notesURL = valid
		}
		var incompatibleOS bool
		pm.downloadURL, pm.assetName, pm.shaSumsURL, incompatibleOS = pickGitHubAsset(p.Assets, platform, allowLoopbackHTTP)
		if incompatibleOS {
			return parsedManifest{}, fmt.Errorf("release assets target a different platform than %s", platform)
		}
		if pm.downloadURL == "" {
			pm.downloadURL = pm.notesURL
		}
		return pm, nil
	}

	// Chaka Update Manifest JSON format
	pm := parsedManifest{
		latestVersion: strings.TrimSpace(p.LatestVersion),
		minVersion:    strings.TrimSpace(p.MinVersion),
		releaseNotes:  truncateNotes(p.ReleaseNotes),
		sha256:        strings.TrimSpace(p.SHA256),
	}
	if valid, err := ValidateHTTPSURL(p.DownloadURL, allowLoopbackHTTP); err == nil {
		pm.downloadURL = valid
	}
	if valid, err := ValidateHTTPSURL(p.NotesURL, allowLoopbackHTTP); err == nil {
		pm.notesURL = valid
	}
	if valid, err := ValidateHTTPSURL(p.FeedURL, allowLoopbackHTTP); err == nil {
		pm.feedURL = valid
	}
	for _, fb := range p.FallbackFeedURLs {
		if valid, err := ValidateHTTPSURL(fb, allowLoopbackHTTP); err == nil {
			pm.fallbacks = append(pm.fallbacks, valid)
		}
	}

	osOnly := platform
	if idx := strings.IndexByte(platform, '-'); idx > 0 {
		osOnly = platform[:idx]
	}
	var entry *platformEntry
	if e, ok := p.Platforms[platform]; ok {
		entry = &e
	} else if e, ok := p.Platforms[osOnly]; ok {
		entry = &e
	}
	if entry != nil {
		if v := strings.TrimSpace(entry.LatestVersion); v != "" {
			pm.latestVersion = v
		}
		if v := strings.TrimSpace(entry.MinVersion); v != "" {
			pm.minVersion = MaxVersion(pm.minVersion, v)
		}
		if v := strings.TrimSpace(entry.DownloadURL); v != "" {
			if valid, err := ValidateHTTPSURL(v, allowLoopbackHTTP); err == nil {
				pm.downloadURL = valid
			}
		}
		if v := strings.TrimSpace(entry.NotesURL); v != "" {
			if valid, err := ValidateHTTPSURL(v, allowLoopbackHTTP); err == nil {
				pm.notesURL = valid
			}
		}
		if v := strings.TrimSpace(entry.ReleaseNotes); v != "" {
			pm.releaseNotes = truncateNotes(v)
		}
		if v := strings.TrimSpace(entry.SHA256); v != "" {
			pm.sha256 = v
		}
	}
	return pm, nil
}

func splitAssetTokens(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || r == '/' || r == ' '
	})
}

func detectAssetOS(name string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".dmg") || strings.HasSuffix(lower, ".pkg"):
		return "darwin"
	case strings.HasSuffix(lower, ".exe") || strings.HasSuffix(lower, ".msi"):
		return "windows"
	case strings.HasSuffix(lower, ".apk") || strings.HasSuffix(lower, ".aab"):
		return "android"
	case strings.HasSuffix(lower, ".ipa"):
		return "ios"
	case strings.HasSuffix(lower, ".appimage") || strings.HasSuffix(lower, ".deb") || strings.HasSuffix(lower, ".rpm"):
		return "linux"
	}
	for _, tok := range splitAssetTokens(lower) {
		switch tok {
		case "macos", "darwin", "osx":
			return "darwin"
		case "windows", "win64", "win32", "win":
			return "windows"
		case "android":
			return "android"
		case "ios", "iphoneos":
			return "ios"
		case "linux":
			return "linux"
		}
	}
	return ""
}

func assetConflictsArch(name, arch string) bool {
	lower := strings.ToLower(name)
	tokens := splitAssetTokens(lower)
	hasArm64 := false
	hasAmd64 := strings.Contains(lower, "x86_64")
	for _, tok := range tokens {
		switch tok {
		case "universal":
			return false
		case "arm64", "aarch64":
			hasArm64 = true
		case "amd64", "x64", "x86":
			hasAmd64 = true
		}
	}
	switch strings.ToLower(arch) {
	case "arm64":
		return hasAmd64 && !hasArm64
	case "amd64", "x86_64":
		return hasArm64 && !hasAmd64
	default:
		return false
	}
}

func pickGitHubAsset(assets []struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}, platform string, allowLoopbackHTTP bool) (downloadURL, assetName, shaSumsURL string, incompatibleOS bool) {
	osName, arch := platform, ""
	if parts := strings.SplitN(platform, "-", 2); len(parts) == 2 {
		osName, arch = parts[0], parts[1]
	}
	osName = strings.ToLower(osName)
	arch = strings.ToLower(arch)

	var prefs []string
	switch osName {
	case "darwin":
		prefs = []string{".zip", ".dmg", ".tar.gz"}
	case "windows":
		prefs = []string{".zip", ".exe", ".msi"}
	case "android":
		prefs = []string{".apk"}
	case "ios":
		prefs = []string{".ipa", ".zip"}
	default:
		prefs = []string{".tar.gz", ".appimage", ".deb", ".zip"}
	}

	bestScore := -1
	otherOSCount := 0
	compatibleOrNeutralCount := 0
	for _, a := range assets {
		origName := strings.TrimSpace(a.Name)
		name := strings.ToLower(origName)
		if name == "" {
			continue
		}
		valid, err := ValidateHTTPSURL(a.BrowserDownloadURL, allowLoopbackHTTP)
		if err != nil {
			continue
		}
		if name == "sha256sums.txt" {
			shaSumsURL = valid
			continue
		}
		if strings.HasSuffix(name, ".sha256") {
			continue
		}
		if assetOS := detectAssetOS(name); assetOS != "" && osName != "" && assetOS != osName {
			otherOSCount++
			continue
		}
		compatibleOrNeutralCount++
		if osName != "android" && arch != "" && assetConflictsArch(name, arch) {
			continue
		}
		score := 0
		if osName == "android" {
			switch arch {
			case "arm64", "arm64-v8a":
				if strings.Contains(name, "arm64") {
					score += 20
				} else if strings.Contains(name, "universal") {
					score += 10
				} else if strings.Contains(name, "x86_64") || strings.Contains(name, "amd64") || strings.Contains(name, "armeabi") || strings.Contains(name, "-x86.") || strings.Contains(name, "-x86-") {
					score -= 25
				}
			case "amd64", "x86_64":
				if strings.Contains(name, "x86_64") || strings.Contains(name, "amd64") {
					score += 20
				} else if strings.Contains(name, "universal") {
					score += 10
				} else if strings.Contains(name, "arm64") || strings.Contains(name, "armeabi") {
					score -= 25
				}
			default:
				if strings.Contains(name, "universal") {
					score += 10
				}
			}
		} else if arch != "" && strings.Contains(name, arch) {
			score += 20
		}
		if osName == "darwin" && (strings.Contains(name, "macos") || strings.Contains(name, "darwin")) {
			score += 10
		} else if osName != "" && strings.Contains(name, osName) {
			score += 10
		}
		extScore := 0
		for i, ext := range prefs {
			if strings.HasSuffix(name, ext) {
				extScore = (len(prefs) - i) * 2
				break
			}
		}
		if extScore == 0 {
			continue
		}
		score += extScore
		if score > bestScore {
			bestScore = score
			downloadURL = valid
			assetName = origName
		}
	}
	incompatibleOS = downloadURL == "" && otherOSCount > 0 && compatibleOrNeutralCount == 0
	return downloadURL, assetName, shaSumsURL, incompatibleOS
}

func (c *Client) fetchSHA256FromSums(ctx context.Context, sumsURL, assetName, userAgent, proxyURL string) string {
	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return ""
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := c.doWithFallback(req, proxyURL)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return ""
	}
	return parseSHA256Sums(raw, assetName)
}

func parseSHA256Sums(raw []byte, assetName string) string {
	target := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(assetName), "./"))
	if target == "" {
		return ""
	}
	lines := strings.Split(string(raw), "\n")
	for _, line := range lines {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		if len(hash) != 64 {
			continue
		}
		validHex := true
		for i := 0; i < len(hash); i++ {
			ch := hash[i]
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				validHex = false
				break
			}
		}
		if !validHex {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(fields[1]), "*"), "./")
		if strings.ToLower(name) == target {
			return hash
		}
	}
	return ""
}

func truncateNotes(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) > maxNotesRunes {
		return strings.TrimSpace(string(r[:maxNotesRunes])) + "..."
	}
	return s
}

func dedupeURLs(primary string, lists ...[]string) []string {
	seen := map[string]struct{}{}
	if p := strings.TrimSpace(primary); p != "" {
		seen[strings.ToLower(p)] = struct{}{}
	}
	out := make([]string, 0)
	for _, list := range lists {
		for _, raw := range list {
			u := strings.TrimSpace(raw)
			if u == "" {
				continue
			}
			key := strings.ToLower(u)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, u)
		}
	}
	return out
}

// Check executes a complete update evaluation across configured feed URLs,
// silent migrations, fallbacks, and optional inline backend metadata.
func (c *Client) Check(ctx context.Context, req CheckRequest) CheckResult {
	platform := strings.TrimSpace(req.Platform)
	if platform == "" {
		platform = runtime.GOOS + "-" + runtime.GOARCH
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "none"
	}
	info := v1.UpdateInfo{
		Status:         v1.UpdateUnconfigured,
		CurrentVersion: strings.TrimSpace(req.CurrentVersion),
		FeedURL:        strings.TrimSpace(req.FeedURL),
		Source:         source,
		AutoCheck:      req.AutoCheck,
		CheckedAtUnix:  time.Now().Unix(),
	}
	ua := fmt.Sprintf("Chaka/%s (%s)", info.CurrentVersion, platform)

	hasInline := strings.TrimSpace(req.InlineLatestVersion) != "" || strings.TrimSpace(req.InlineMinVersion) != ""
	var pm parsedManifest
	var fetchErr error
	var migratedURL string
	var fallbacks []string
	fetched := false

	if info.FeedURL != "" {
		candidates := append([]string{info.FeedURL}, dedupeURLs(info.FeedURL, req.FallbackFeedURLs)...)
		for _, cand := range candidates {
			allowLoopback := isLoopbackHTTPURL(cand)
			if _, err := ValidateHTTPSURL(cand, allowLoopback); err != nil {
				fetchErr = err
				continue
			}
			got, effURL, redirected, err := c.fetchManifest(ctx, cand, platform, ua, req.ProxyURL)
			if err != nil {
				fetchErr = err
				continue
			}
			pm = got
			fetched = true
			if redirected && effURL != "" && !strings.EqualFold(effURL, info.FeedURL) {
				migratedURL = effURL
				info.FeedURL = effURL
			}
			// Silent probe-before-commit feed_url migration advertised inside the manifest.
			if pm.feedURL != "" && !strings.EqualFold(pm.feedURL, cand) {
				probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				probed, probeEff, _, probeErr := c.fetchManifest(probeCtx, pm.feedURL, platform, ua, req.ProxyURL)
				cancel()
				if probeErr == nil {
					pm = probed
					migratedURL = probeEff
					if migratedURL == "" {
						migratedURL = pm.feedURL
					}
					info.FeedURL = migratedURL
				}
			}
			fallbacks = dedupeURLs(info.FeedURL, pm.fallbacks, req.FallbackFeedURLs, []string{cand})
			break
		}
	}

	if fetched {
		info.LatestVersion = pm.latestVersion
		info.MinVersion = pm.minVersion
		info.DownloadURL = pm.downloadURL
		info.NotesURL = pm.notesURL
		info.ReleaseNotes = pm.releaseNotes
		info.SHA256 = pm.sha256
	}

	// Merge optional inline metadata from backend bootstrap.
	allowInlineLoopback := isLoopbackHTTPURL(info.FeedURL)
	if info.LatestVersion == "" && strings.TrimSpace(req.InlineLatestVersion) != "" {
		info.LatestVersion = strings.TrimSpace(req.InlineLatestVersion)
	}
	info.MinVersion = MaxVersion(info.MinVersion, req.InlineMinVersion)
	if info.DownloadURL == "" && strings.TrimSpace(req.InlineDownloadURL) != "" {
		if valid, err := ValidateHTTPSURL(req.InlineDownloadURL, allowInlineLoopback); err == nil {
			info.DownloadURL = valid
		}
	}
	if info.NotesURL == "" && strings.TrimSpace(req.InlineNotesURL) != "" {
		if valid, err := ValidateHTTPSURL(req.InlineNotesURL, allowInlineLoopback); err == nil {
			info.NotesURL = valid
		}
	}

	if !fetched && !hasInline {
		if info.FeedURL == "" {
			info.Status = v1.UpdateUnconfigured
			return CheckResult{Info: info}
		}
		info.Status = v1.UpdateError
		if fetchErr != nil {
			info.Error = fetchErr.Error()
		} else {
			info.Error = "failed to reach update source"
		}
		return CheckResult{Info: info}
	}

	if info.MinVersion != "" {
		if cmp, ok := CompareVersions(info.CurrentVersion, info.MinVersion); ok && cmp < 0 {
			info.Status = v1.UpdateRequired
			return CheckResult{Info: info, MigratedFeedURL: migratedURL, FallbackFeedURLs: fallbacks}
		}
	}
	if info.LatestVersion != "" {
		if cmp, ok := CompareVersions(info.CurrentVersion, info.LatestVersion); ok && cmp < 0 {
			info.Status = v1.UpdateAvailable
			return CheckResult{Info: info, MigratedFeedURL: migratedURL, FallbackFeedURLs: fallbacks}
		}
	}
	if info.LatestVersion != "" || info.MinVersion != "" {
		info.Status = v1.UpdateUpToDate
	} else {
		info.Status = v1.UpdateUnconfigured
	}
	return CheckResult{
		Info:             info,
		MigratedFeedURL:  migratedURL,
		FallbackFeedURLs: fallbacks,
	}
}
