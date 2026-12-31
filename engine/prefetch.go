package engine

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/asumi39/chaka-core/overlay"
	"gopkg.in/yaml.v3"
)

const (
	prefetchMaxBytes       = 20 << 20 // 20 MiB safety cap per rule-provider file
	prefetchMaxConcurrency = 2
	prefetchRequestTimeout = 10 * time.Second
)

type prefetchRuleProvider struct {
	Type string `yaml:"type"`
	URL  string `yaml:"url"`
	Path string `yaml:"path"`
}

// PrefetchRuleProviders pre-downloads missing HTTP rule-provider files referenced
// by the mobile FD overlay into DataDir so restricted VPN extensions avoid
// cold-start blocking and peak parse/download allocations during startTunnel.
func (c *Controller) PrefetchRuleProviders(ctx context.Context) error {
	c.mu.Lock()
	baseYAML := append([]byte(nil), c.baseYAML...)
	dataDir := c.dataDir
	mode := c.mode
	mixedPort := c.mixedPort
	controllerAddr := c.controllerAddr
	activeTS := c.tsMgr.ActiveOverlay()
	ownerUID := c.ownerUID
	c.mu.Unlock()

	if len(baseYAML) == 0 || dataDir == "" {
		return nil
	}

	compiled, err := overlay.Compile(baseYAML, overlay.Options{
		Mode:           string(mode),
		MixedPort:      mixedPort,
		EnableTUN:      true,
		TunFD:          1,
		ControllerAddr: controllerAddr,
		ActiveTailnet:  activeTS,
	})
	if err != nil {
		return err
	}

	var parsed struct {
		RuleProviders map[string]prefetchRuleProvider `yaml:"rule-providers"`
	}
	if err := yaml.Unmarshal(compiled, &parsed); err != nil {
		return err
	}
	if len(parsed.RuleProviders) == 0 {
		return nil
	}

	cleanRoot := filepath.Clean(dataDir)
	type job struct {
		name   string
		url    string
		target string
	}
	var jobs []job
	for name, rp := range parsed.RuleProviders {
		if !strings.EqualFold(strings.TrimSpace(rp.Type), "http") {
			continue
		}
		rawURL := strings.TrimSpace(rp.URL)
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			continue
		}
		relPath := strings.TrimSpace(rp.Path)
		if relPath == "" || filepath.IsAbs(relPath) {
			continue
		}
		target := filepath.Clean(filepath.Join(cleanRoot, relPath))
		if target == cleanRoot || !strings.HasPrefix(target, cleanRoot+string(os.PathSeparator)) {
			continue
		}
		if fi, statErr := os.Stat(target); statErr == nil && fi.Size() > 0 {
			continue
		}
		jobs = append(jobs, job{name: name, url: rawURL, target: target})
	}
	if len(jobs) == 0 {
		return nil
	}

	client := &http.Client{Timeout: prefetchRequestTimeout}
	sem := make(chan struct{}, prefetchMaxConcurrency)
	var wg sync.WaitGroup
	for _, j := range jobs {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(j job) {
			defer func() {
				<-sem
				wg.Done()
			}()
			if err := downloadRuleProvider(ctx, client, j.url, j.target, ownerUID); err != nil {
				log.Printf("engine: prefetch rule-provider %q failed: %v", j.name, err)
			}
		}(j)
	}
	wg.Wait()
	return ctx.Err()
}

func downloadRuleProvider(ctx context.Context, client *http.Client, rawURL, target string, ownerUID int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return http.ErrNotSupported
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	// Stream to disk: rule-provider files can be ~20 MiB and prefetch runs
	// in the host app, where holding each body in memory inflates footprint.
	tmp := target + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, prefetchMaxBytes+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n == 0 || n > prefetchMaxBytes {
		_ = os.Remove(tmp)
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		return os.ErrInvalid
	}
	if ownerUID > 0 {
		_ = os.Chown(tmp, ownerUID, -1)
	}
	return os.Rename(tmp, target)
}
