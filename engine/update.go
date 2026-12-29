package engine

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
	"github.com/asumi39/chaka-core/updater"
)

const (
	updateCacheTTL     = 6 * time.Hour
	updateStartupDelay = 10 * time.Second
)

type persistedUpdateConfig struct {
	AutoCheck          *bool          `json:"autoCheck,omitempty"`
	MigratedFeedURL    string         `json:"migratedFeedUrl,omitempty"`
	MigratedFrom       string         `json:"migratedFrom,omitempty"`
	FallbackFeedURLs   []string       `json:"fallbackFeedUrls,omitempty"`
	LastClientVersion  string         `json:"lastClientVersion,omitempty"`
	LastClientPlatform string         `json:"lastClientPlatform,omitempty"`
	LastResultPlatform string         `json:"lastResultPlatform,omitempty"`
	LastResult         *v1.UpdateInfo `json:"lastResult,omitempty"`
}

func (c *Controller) updateConfigPath() string {
	return filepath.Join(c.dataDir, "update_config.json")
}

func (c *Controller) autoCheckEnabledLocked() bool {
	if c.updateCfg.AutoCheck == nil {
		return true
	}
	return *c.updateCfg.AutoCheck
}

func (c *Controller) loadUpdateConfigLocked() {
	if c.dataDir == "" {
		return
	}
	raw, err := os.ReadFile(c.updateConfigPath())
	if err != nil {
		return
	}
	_ = json.Unmarshal(raw, &c.updateCfg)
}

func (c *Controller) saveUpdateConfigLocked() {
	if c.dataDir == "" {
		return
	}
	raw, err := json.MarshalIndent(c.updateCfg, "", "  ")
	if err != nil {
		return
	}
	if err := writeFileAtomicOwned(c.updateConfigPath(), raw, 0o600, c.ownerUID); err != nil {
		log.Printf("engine: save update_config.json failed: %v", err)
	}
}

func (c *Controller) resetBackendUpdateStateLocked() {
	c.updateCfg.MigratedFeedURL = ""
	c.updateCfg.MigratedFrom = ""
	c.updateCfg.FallbackFeedURLs = nil
	c.updateCfg.LastResult = nil
	c.updateCfg.LastResultPlatform = ""
	c.saveUpdateConfigLocked()
}

func (c *Controller) resolveUpdateSourceLocked() (feedURL string, fallbacks []string, source string) {
	if backendFeed := strings.TrimSpace(c.account.ClientUpdate.FeedURL); backendFeed != "" {
		resolved := backendFeed
		if c.updateCfg.MigratedFeedURL != "" && strings.EqualFold(c.updateCfg.MigratedFrom, backendFeed) {
			resolved = c.updateCfg.MigratedFeedURL
		}
		fbs := dedupeBases(resolved, c.updateCfg.FallbackFeedURLs, c.account.ClientUpdate.FallbackFeedURLs, []string{backendFeed})
		return resolved, fbs, "backend"
	}
	if strings.TrimSpace(c.account.ClientUpdate.LatestVersion) != "" || strings.TrimSpace(c.account.ClientUpdate.MinVersion) != "" {
		return "", nil, "inline"
	}
	return "", nil, "none"
}

func (c *Controller) hasAnyUpdateSourceLocked() bool {
	feedURL, _, src := c.resolveUpdateSourceLocked()
	return feedURL != "" || src == "inline"
}

func (c *Controller) updateInfoLocked() *v1.UpdateInfo {
	autoCheck := c.autoCheckEnabledLocked()
	feedURL, _, source := c.resolveUpdateSourceLocked()
	if c.updateCfg.LastResult != nil {
		copyInfo := *c.updateCfg.LastResult
		copyInfo.AutoCheck = autoCheck
		if copyInfo.FeedURL == "" {
			copyInfo.FeedURL = feedURL
		}
		if copyInfo.Source == "" {
			copyInfo.Source = source
		}
		return &copyInfo
	}
	return &v1.UpdateInfo{
		Status:         v1.UpdateUnconfigured,
		CurrentVersion: CoreVersion,
		FeedURL:        feedURL,
		Source:         source,
		AutoCheck:      autoCheck,
	}
}

func (c *Controller) startUpdateLoop(ctx context.Context) {
	go func() {
		timer := time.NewTimer(updateStartupDelay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		runOnce := func() {
			c.mu.Lock()
			enabled := c.autoCheckEnabledLocked() && c.hasAnyUpdateSourceLocked()
			c.mu.Unlock()
			if !enabled {
				return
			}
			uctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if _, err := c.CheckUpdate(uctx, v1.CheckUpdateParams{Force: false}); err != nil {
				log.Printf("auto-update: check failed: %v", err)
			}
		}

		runOnce()
		ticker := time.NewTicker(updateCacheTTL)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runOnce()
			}
		}
	}()
}

// CheckUpdate checks the update metadata supplied exclusively by the signed-in backend runtime JSON.
func (c *Controller) CheckUpdate(ctx context.Context, p v1.CheckUpdateParams) (v1.UpdateInfo, error) {
	c.mu.Lock()
	currentVer := strings.TrimSpace(p.CurrentVersion)
	clientMetaUpdated := false
	if currentVer != "" {
		if c.updateCfg.LastClientVersion != currentVer {
			c.updateCfg.LastClientVersion = currentVer
			clientMetaUpdated = true
		}
	} else if c.updateCfg.LastClientVersion != "" {
		currentVer = c.updateCfg.LastClientVersion
	} else {
		currentVer = CoreVersion
	}

	platform := strings.TrimSpace(p.Platform)
	if platform != "" {
		if c.updateCfg.LastClientPlatform != platform {
			c.updateCfg.LastClientPlatform = platform
			clientMetaUpdated = true
		}
	} else if c.updateCfg.LastClientPlatform != "" {
		platform = c.updateCfg.LastClientPlatform
	} else {
		platform = runtime.GOOS + "-" + runtime.GOARCH
	}

	feedURL, fallbacks, source := c.resolveUpdateSourceLocked()
	autoCheck := c.autoCheckEnabledLocked()
	inline := c.account.ClientUpdate
	backendFeed := strings.TrimSpace(inline.FeedURL)
	cached := c.updateCfg.LastResult
	proxyURL := ""
	if c.useLocalMixedProxyLocked() {
		proxyURL = "http://127.0.0.1:" + itoaPort(c.mixedPort)
	}
	if !p.Force && cached != nil &&
		cached.CurrentVersion == currentVer &&
		c.updateCfg.LastResultPlatform == platform &&
		strings.EqualFold(cached.FeedURL, feedURL) &&
		cached.Source == source &&
		cached.Status != v1.UpdateError &&
		cached.CheckedAtUnix > 0 &&
		time.Now().Unix()-cached.CheckedAtUnix < int64(updateCacheTTL.Seconds()) {
		if clientMetaUpdated {
			c.saveUpdateConfigLocked()
		}
		out := *cached
		out.AutoCheck = autoCheck
		c.mu.Unlock()
		return out, nil
	}
	c.mu.Unlock()

	res := c.updateClient.Check(ctx, updater.CheckRequest{
		CurrentVersion:      currentVer,
		Platform:            platform,
		FeedURL:             feedURL,
		FallbackFeedURLs:    fallbacks,
		Source:              source,
		AutoCheck:           autoCheck,
		ProxyURL:            proxyURL,
		InlineLatestVersion: inline.LatestVersion,
		InlineMinVersion:    inline.MinVersion,
		InlineDownloadURL:   inline.DownloadURL,
		InlineNotesURL:      inline.NotesURL,
	})

	c.mu.Lock()
	if res.MigratedFeedURL != "" && source == "backend" && backendFeed != "" {
		c.updateCfg.MigratedFrom = backendFeed
		c.updateCfg.MigratedFeedURL = res.MigratedFeedURL
	}
	if len(res.FallbackFeedURLs) > 0 {
		c.updateCfg.FallbackFeedURLs = dedupeBases(res.Info.FeedURL, res.FallbackFeedURLs)
	}
	infoCopy := res.Info
	c.updateCfg.LastResult = &infoCopy
	c.updateCfg.LastResultPlatform = platform
	c.saveUpdateConfigLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return res.Info, nil
}

// SetUpdateConfig updates the automatic update check preference.
func (c *Controller) SetUpdateConfig(p v1.SetUpdateConfigParams) (v1.UpdateInfo, error) {
	c.mu.Lock()
	if p.AutoCheck != nil {
		val := *p.AutoCheck
		c.updateCfg.AutoCheck = &val
	}
	c.saveUpdateConfigLocked()
	info := *c.updateInfoLocked()
	snap := c.snapshotLocked()
	c.mu.Unlock()
	c.notify(snap)
	return info, nil
}

func itoaPort(port int) string {
	if port <= 0 {
		return "7893"
	}
	return string(appendUint(nil, uint64(port)))
}

func appendUint(dst []byte, v uint64) []byte {
	if v == 0 {
		return append(dst, '0')
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return append(dst, buf[i:]...)
}
