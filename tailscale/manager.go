// Package tailscale provides mutually exclusive single-active management
// across embedded tsnet profiles (all platforms) and desktop system tailscaled.
package tailscale

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/asumi39/chaka-core/overlay"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

type persistedProfile struct {
	ID                     string   `json:"id"`
	Name                   string   `json:"name"`
	Hostname               string   `json:"hostname,omitempty"`
	AuthKey                string   `json:"authKey,omitempty"`
	ControlURL             string   `json:"controlUrl,omitempty"`
	AcceptRoutes           bool     `json:"acceptRoutes"`
	ExitNode               string   `json:"exitNode,omitempty"`
	ExitNodeAllowLanAccess bool     `json:"exitNodeAllowLanAccess,omitempty"`
	SubnetRoutes           []string `json:"subnetRoutes,omitempty"`
	IPs                    []string `json:"ips,omitempty"`
	Authenticated          bool     `json:"authenticated,omitempty"`
}

type loginSession struct {
	cancel   context.CancelFunc
	done     chan struct{}
	status   string
	authURL  string
	errMsg   string
	autoName bool
}

// Manager enforces at most one active Tailnet across both drivers.
type Manager struct {
	mu       sync.Mutex
	dataDir  string
	ownerUID int
	profiles []persistedProfile
	activeID string
	system   *SystemDriver
	driver   LoginDriver
	logins   map[string]*loginSession
}

// NewManager loads persisted embedded profiles under dataDir.
func NewManager(dataDir string, sys *SystemDriver) (*Manager, error) {
	if sys == nil {
		sys = NewSystemDriver(nil)
	}
	m := &Manager{
		dataDir:  dataDir,
		ownerUID: -1,
		system:   sys,
		driver:   defaultLoginDriver(),
		logins:   map[string]*loginSession{},
	}
	if dataDir != "" {
		if err := os.MkdirAll(filepath.Join(dataDir, "tailnets"), 0o700); err != nil {
			return nil, fmt.Errorf("tailscale: mkdir tailnets: %w", err)
		}
		if err := m.loadLocked(); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *Manager) storePath() string {
	return filepath.Join(m.dataDir, "tailnets.json")
}

func (m *Manager) stateDir(id string) string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, "tailnets", id)
}

// SetOwnerUID sets the non-root UID that should own persisted files/state dirs
// when the daemon runs as root in privileged LaunchDaemon mode.
func (m *Manager) SetOwnerUID(uid int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if uid > 0 {
		m.ownerUID = uid
	} else {
		m.ownerUID = -1
	}
}

func (m *Manager) chownIfRootLocked(path string) {
	if m.ownerUID <= 0 || os.Geteuid() != 0 {
		return
	}
	_ = os.Chown(path, m.ownerUID, -1)
}

func (m *Manager) chownTreeIfRootLocked(root string) {
	if root == "" || m.ownerUID <= 0 || os.Geteuid() != 0 {
		return
	}
	_ = filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		_ = os.Chown(p, m.ownerUID, -1)
		return nil
	})
}

// SetLoginDriver overrides the interactive OAuth login driver (used by tests).
func (m *Manager) SetLoginDriver(d LoginDriver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d == nil {
		m.driver = defaultLoginDriver()
		return
	}
	m.driver = d
}

// Close cancels all in-progress interactive login sessions cleanly.
func (m *Manager) Close() {
	m.mu.Lock()
	sessions := make([]*loginSession, 0, len(m.logins))
	for _, s := range m.logins {
		s.cancel()
		sessions = append(sessions, s)
	}
	m.mu.Unlock()
	for _, s := range sessions {
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
		}
	}
}

func (m *Manager) loadLocked() error {
	raw, err := os.ReadFile(m.storePath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("tailscale: read store: %w", err)
	}
	var disk struct {
		ActiveID string             `json:"activeId,omitempty"`
		Profiles []persistedProfile `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		return fmt.Errorf("tailscale: parse store: %w", err)
	}
	for i := range disk.Profiles {
		p := &disk.Profiles[i]
		if !p.Authenticated {
			if strings.TrimSpace(p.AuthKey) != "" {
				p.Authenticated = true
			} else if m.dataDir != "" {
				if _, statErr := os.Stat(filepath.Join(m.stateDir(p.ID), "tailscaled.state")); statErr == nil {
					p.Authenticated = true
				}
			}
		}
	}
	m.profiles = disk.Profiles
	m.activeID = disk.ActiveID
	return nil
}

func (m *Manager) saveLocked() error {
	if m.dataDir == "" {
		return nil
	}
	disk := struct {
		ActiveID string             `json:"activeId,omitempty"`
		Profiles []persistedProfile `json:"profiles"`
	}{
		ActiveID: m.activeID,
		Profiles: m.profiles,
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	path := m.storePath()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tailnets-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	m.chownIfRootLocked(tmpPath)
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// AddEmbedded creates an isolated embedded tsnet profile using official Tailscale.
func (m *Manager) AddEmbedded(p v1.AddEmbeddedTailnetParams) (v1.TailnetProfile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := ValidateOfficialControlURL(p.ControlURL); err != nil {
		return v1.TailnetProfile{}, err
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return v1.TailnetProfile{}, fmt.Errorf("tailnet name is required")
	}
	authKey := strings.TrimSpace(p.AuthKey)
	id := newProfileID(name)
	rec := persistedProfile{
		ID:                     id,
		Name:                   name,
		Hostname:               strings.TrimSpace(p.Hostname),
		AuthKey:                authKey,
		ControlURL:             "",
		AcceptRoutes:           p.AcceptRoutes,
		ExitNode:               strings.TrimSpace(p.ExitNode),
		ExitNodeAllowLanAccess: p.ExitNodeAllowLanAccess,
		SubnetRoutes:           slices.Clone(p.SubnetRoutes),
		Authenticated:          authKey != "",
	}
	if m.dataDir != "" {
		if err := os.MkdirAll(m.stateDir(id), 0o700); err != nil {
			return v1.TailnetProfile{}, fmt.Errorf("tailscale: create state dir: %w", err)
		}
		m.chownIfRootLocked(m.stateDir(id))
	}
	m.profiles = append(m.profiles, rec)
	if err := m.saveLocked(); err != nil {
		return v1.TailnetProfile{}, err
	}
	return m.toPublicLocked(rec), nil
}

// StartOAuthLogin creates a profile and runs interactive official Tailscale browser OAuth.
// It waits up to 15s for the auth URL (or immediate completion/failure) before returning.
func (m *Manager) StartOAuthLogin(
	ctx context.Context,
	p v1.StartTailnetLoginParams,
	proxyAddr string,
	onUpdate func(),
	onComplete func(profileID string, err error),
) (v1.TailnetProfile, error) {
	m.mu.Lock()
	rawName := strings.TrimSpace(p.Name)
	autoName := false
	name := rawName
	if name == "" {
		name = "Tailscale"
		autoName = true
	}
	id := newProfileID(name)
	hostname := strings.TrimSpace(p.Hostname)
	if hostname == "" {
		hostname = "chaka"
		for _, existing := range m.profiles {
			if strings.EqualFold(existing.Hostname, "chaka") {
				parts := strings.Split(id, "-")
				hostname = "chaka-" + parts[len(parts)-1]
				break
			}
		}
	}
	rec := persistedProfile{
		ID:                     id,
		Name:                   name,
		Hostname:               hostname,
		ControlURL:             "",
		AcceptRoutes:           p.AcceptRoutes,
		ExitNode:               strings.TrimSpace(p.ExitNode),
		ExitNodeAllowLanAccess: p.ExitNodeAllowLanAccess,
		SubnetRoutes:           slices.Clone(p.SubnetRoutes),
		Authenticated:          false,
	}
	stateDir := m.stateDir(id)
	if m.dataDir != "" {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			m.mu.Unlock()
			return v1.TailnetProfile{}, fmt.Errorf("tailscale: create state dir: %w", err)
		}
		m.chownIfRootLocked(stateDir)
	}
	m.profiles = append(m.profiles, rec)
	if err := m.saveLocked(); err != nil {
		m.profiles = slices.DeleteFunc(m.profiles, func(pr persistedProfile) bool { return pr.ID == id })
		m.mu.Unlock()
		return v1.TailnetProfile{}, err
	}

	loginCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	sess := &loginSession{
		cancel:   cancel,
		done:     make(chan struct{}),
		status:   "starting",
		autoName: autoName,
	}
	m.logins[id] = sess
	driver := m.driver
	m.mu.Unlock()

	ready := make(chan struct{})
	var readyOnce sync.Once
	signalReady := func() { readyOnce.Do(func() { close(ready) }) }

	go func() {
		defer close(sess.done)
		defer cancel()
		defer signalReady()

		res, err := driver.RunInteractiveLogin(loginCtx, LoginRequest{
			ProfileID: id,
			StateDir:  stateDir,
			Hostname:  hostname,
			ProxyAddr: proxyAddr,
		}, LoginCallbacks{
			OnAuthURL: func(u string) {
				m.mu.Lock()
				if cur, ok := m.logins[id]; ok && cur == sess {
					cur.authURL = u
					cur.status = "needs_auth"
					cur.errMsg = ""
				}
				m.mu.Unlock()
				signalReady()
				if onUpdate != nil {
					onUpdate()
				}
			},
			OnStatus: func(status string) {
				m.mu.Lock()
				if cur, ok := m.logins[id]; ok && cur == sess {
					cur.status = status
				}
				m.mu.Unlock()
				if onUpdate != nil {
					onUpdate()
				}
			},
		})

		if err == nil {
			m.mu.Lock()
			found := false
			if idx := slices.IndexFunc(m.profiles, func(pr persistedProfile) bool { return pr.ID == id }); idx >= 0 {
				found = true
				prof := &m.profiles[idx]
				prof.Authenticated = true
				prof.IPs = slices.Clone(res.IPs)
				if sess.autoName && strings.TrimSpace(res.TailnetName) != "" {
					prof.Name = strings.TrimSpace(res.TailnetName)
				}
				if cur, ok := m.logins[id]; ok && cur == sess {
					delete(m.logins, id)
				}
				m.chownTreeIfRootLocked(stateDir)
				_ = m.saveLocked()
			}
			m.mu.Unlock()
			if found && onComplete != nil {
				onComplete(id, nil)
			}
			return
		}

		// Explicit cancellation is cleaned up by CancelOAuthLogin / Remove.
		if loginCtx.Err() == context.Canceled {
			return
		}

		m.mu.Lock()
		if cur, ok := m.logins[id]; ok && cur == sess {
			cur.status = "error"
			cur.errMsg = err.Error()
		}
		m.mu.Unlock()
		if onComplete != nil {
			onComplete(id, err)
		}
	}()

	waitCtx, waitCancel := context.WithTimeout(ctx, 15*time.Second)
	defer waitCancel()
	select {
	case <-ready:
	case <-waitCtx.Done():
	}

	m.mu.Lock()
	idx := slices.IndexFunc(m.profiles, func(pr persistedProfile) bool { return pr.ID == id })
	if idx < 0 {
		m.mu.Unlock()
		return v1.TailnetProfile{}, fmt.Errorf("tailnet login was canceled")
	}
	sessErr := ""
	if cur, ok := m.logins[id]; ok && cur == sess && cur.status == "error" && !m.profiles[idx].Authenticated {
		sessErr = cur.errMsg
		delete(m.logins, id)
		m.profiles = slices.Delete(m.profiles, idx, idx+1)
		if m.activeID == id {
			m.activeID = ""
		}
		_ = m.saveLocked()
		m.mu.Unlock()
		if m.dataDir != "" {
			_ = os.RemoveAll(stateDir)
		}
		return v1.TailnetProfile{}, fmt.Errorf("%s", sessErr)
	}
	out := m.toPublicLocked(m.profiles[idx])
	m.mu.Unlock()
	return out, nil
}

// CancelOAuthLogin cancels an in-progress login and removes the profile if never authenticated.
func (m *Manager) CancelOAuthLogin(id string) error {
	m.mu.Lock()
	sess, hasSess := m.logins[id]
	if hasSess {
		sess.cancel()
	}
	m.mu.Unlock()

	if hasSess {
		select {
		case <-sess.done:
		case <-time.After(3 * time.Second):
		}
	}

	m.mu.Lock()
	if cur, ok := m.logins[id]; ok && cur == sess {
		delete(m.logins, id)
	}
	idx := slices.IndexFunc(m.profiles, func(pr persistedProfile) bool { return pr.ID == id })
	shouldDelete := idx >= 0 && !m.profiles[idx].Authenticated
	stateDir := ""
	if shouldDelete {
		m.profiles = slices.Delete(m.profiles, idx, idx+1)
		if m.activeID == id {
			m.activeID = ""
		}
		if m.dataDir != "" {
			stateDir = m.stateDir(id)
		}
		if err := m.saveLocked(); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	m.mu.Unlock()

	if stateDir != "" {
		_ = os.RemoveAll(stateDir)
	}
	return nil
}

// Remove deletes an embedded profile and clears it if active.
func (m *Manager) Remove(id string) error {
	m.mu.Lock()
	sess, hasSess := m.logins[id]
	if hasSess {
		sess.cancel()
	}
	m.mu.Unlock()

	if hasSess {
		select {
		case <-sess.done:
		case <-time.After(3 * time.Second):
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.logins, id)
	idx := slices.IndexFunc(m.profiles, func(p persistedProfile) bool { return p.ID == id })
	if idx < 0 {
		return fmt.Errorf("embedded tailnet %q not found", id)
	}
	m.profiles = slices.Delete(m.profiles, idx, idx+1)
	if m.activeID == id {
		m.activeID = ""
	}
	if m.dataDir != "" {
		_ = os.RemoveAll(m.stateDir(id))
	}
	return m.saveLocked()
}

// SetOptions updates mutable routing options on an embedded profile.
func (m *Manager) SetOptions(opts v1.TailnetOptionsParams) (v1.TailnetProfile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	idx := slices.IndexFunc(m.profiles, func(p persistedProfile) bool { return p.ID == opts.ID })
	if idx < 0 {
		return v1.TailnetProfile{}, fmt.Errorf("embedded tailnet %q not found", opts.ID)
	}
	rec := &m.profiles[idx]
	if opts.AcceptRoutes != nil {
		rec.AcceptRoutes = *opts.AcceptRoutes
	}
	if opts.ExitNode != nil {
		rec.ExitNode = strings.TrimSpace(*opts.ExitNode)
	}
	if opts.ExitNodeAllowLanAccess != nil {
		rec.ExitNodeAllowLanAccess = *opts.ExitNodeAllowLanAccess
	}
	if opts.SubnetRoutes != nil {
		rec.SubnetRoutes = slices.Clone(opts.SubnetRoutes)
	}
	if err := m.saveLocked(); err != nil {
		return v1.TailnetProfile{}, err
	}
	return m.toPublicLocked(*rec), nil
}

// List returns all embedded profiles plus desktop system profiles if tailscaled is present.
func (m *Manager) List() v1.TailnetListResult {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]v1.TailnetProfile, 0, len(m.profiles))
	for _, rec := range m.profiles {
		out = append(out, m.toPublicLocked(rec))
	}
	sysAvail := m.system.Available()
	if sysAvail {
		for _, sp := range m.system.ListProfiles() {
			sp.Active = (sp.ID == m.activeID)
			if sp.Active {
				sp.Status = "connected"
			}
			out = append(out, sp)
		}
	}
	return v1.TailnetListResult{
		SystemAvailable: sysAvail,
		ActiveID:        m.activeID,
		Profiles:        out,
	}
}

// Switch enforces mutual exclusion: activating id deactivates any prior embedded/system tailnet.
func (m *Manager) Switch(id string) (*overlay.EmbeddedTailnet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if idx := slices.IndexFunc(m.profiles, func(p persistedProfile) bool { return p.ID == id }); idx >= 0 {
		if _, pending := m.logins[id]; pending && !m.profiles[idx].Authenticated {
			return nil, fmt.Errorf("tailnet sign-in is still pending; complete browser authorization first")
		}
		m.activeID = id
		if err := m.saveLocked(); err != nil {
			return nil, err
		}
		return m.toOverlay(m.profiles[idx]), nil
	}

	if strings.HasPrefix(id, systemPrefix) && m.system.Available() {
		rawID := strings.TrimPrefix(id, systemPrefix)
		if err := m.system.Switch(rawID); err != nil {
			return nil, err
		}
		m.activeID = id
		if err := m.saveLocked(); err != nil {
			return nil, err
		}
		return &overlay.EmbeddedTailnet{
			ID:     id,
			Driver: string(v1.DriverSystem),
		}, nil
	}

	return nil, fmt.Errorf("tailnet %q not found", id)
}

// Disconnect clears the active Tailnet without deleting stored profiles or state dirs.
func (m *Manager) Disconnect() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeID = ""
	return m.saveLocked()
}

// RestoreActiveID restores a previous active profile ID (used for atomic rollback).
func (m *Manager) RestoreActiveID(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeID = id
	return m.saveLocked()
}

// ActiveOverlay returns the overlay descriptor for the currently active Tailnet, or nil if none.
func (m *Manager) ActiveOverlay() *overlay.EmbeddedTailnet {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeID == "" {
		return nil
	}
	if idx := slices.IndexFunc(m.profiles, func(p persistedProfile) bool { return p.ID == m.activeID }); idx >= 0 {
		return m.toOverlay(m.profiles[idx])
	}
	if strings.HasPrefix(m.activeID, systemPrefix) {
		return &overlay.EmbeddedTailnet{
			ID:     m.activeID,
			Driver: string(v1.DriverSystem),
		}
	}
	return nil
}

// ActiveID returns the currently active profile ID (empty if disconnected).
func (m *Manager) ActiveID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeID
}

// StateDir returns the isolated tsnet state directory for an embedded profile.
func (m *Manager) StateDir(id string) string {
	return m.stateDir(id)
}

func (m *Manager) toPublicLocked(p persistedProfile) v1.TailnetProfile {
	status := "idle"
	active := (p.ID == m.activeID)
	if active {
		status = "connected"
	}
	authURL := ""
	errMsg := ""
	if sess, ok := m.logins[p.ID]; ok {
		if sess.status != "" {
			status = sess.status
		}
		authURL = sess.authURL
		errMsg = sess.errMsg
	}
	return v1.TailnetProfile{
		ID:                     p.ID,
		Name:                   p.Name,
		Driver:                 v1.DriverEmbedded,
		Hostname:               p.Hostname,
		ControlURL:             "",
		AcceptRoutes:           p.AcceptRoutes,
		ExitNode:               p.ExitNode,
		ExitNodeAllowLanAccess: p.ExitNodeAllowLanAccess,
		SubnetRoutes:           slices.Clone(p.SubnetRoutes),
		IPs:                    slices.Clone(p.IPs),
		Active:                 active,
		AuthURL:                authURL,
		Status:                 status,
		Error:                  errMsg,
	}
}

func (m *Manager) toOverlay(p persistedProfile) *overlay.EmbeddedTailnet {
	return &overlay.EmbeddedTailnet{
		ID:                     p.ID,
		Name:                   p.Name,
		Driver:                 string(v1.DriverEmbedded),
		Hostname:               p.Hostname,
		AuthKey:                p.AuthKey,
		ControlURL:             p.ControlURL,
		StateDir:               m.stateDir(p.ID),
		AcceptRoutes:           p.AcceptRoutes,
		ExitNode:               p.ExitNode,
		ExitNodeAllowLanAccess: p.ExitNodeAllowLanAccess,
		SubnetRoutes:           slices.Clone(p.SubnetRoutes),
	}
}

func newProfileID(name string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	slug := strings.ToLower(strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return '-'
	}, name))
	slug = strings.Trim(slug, "-")
	if len(slug) > 12 {
		slug = slug[:12]
	}
	if slug == "" {
		slug = "ts"
	}
	return slug + "-" + hex.EncodeToString(b[:])
}
