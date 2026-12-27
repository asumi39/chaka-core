// Package tailscale provides mutually exclusive single-active management
// across embedded tsnet profiles (all platforms) and desktop system tailscaled.
package tailscale

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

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
}

// Manager enforces at most one active Tailnet across both drivers.
type Manager struct {
	mu       sync.Mutex
	dataDir  string
	profiles []persistedProfile
	activeID string
	system   *SystemDriver
}

// NewManager loads persisted embedded profiles under dataDir.
func NewManager(dataDir string, sys *SystemDriver) (*Manager, error) {
	if sys == nil {
		sys = NewSystemDriver(nil)
	}
	m := &Manager{
		dataDir: dataDir,
		system:  sys,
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

// AddEmbedded creates an isolated embedded tsnet profile.
func (m *Manager) AddEmbedded(p v1.AddEmbeddedTailnetParams) (v1.TailnetProfile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	name := strings.TrimSpace(p.Name)
	if name == "" {
		return v1.TailnetProfile{}, fmt.Errorf("tailnet name is required")
	}
	id := newProfileID(name)
	rec := persistedProfile{
		ID:                     id,
		Name:                   name,
		Hostname:               strings.TrimSpace(p.Hostname),
		AuthKey:                strings.TrimSpace(p.AuthKey),
		ControlURL:             strings.TrimSpace(p.ControlURL),
		AcceptRoutes:           p.AcceptRoutes,
		ExitNode:               strings.TrimSpace(p.ExitNode),
		ExitNodeAllowLanAccess: p.ExitNodeAllowLanAccess,
		SubnetRoutes:           slices.Clone(p.SubnetRoutes),
	}
	if m.dataDir != "" {
		if err := os.MkdirAll(m.stateDir(id), 0o700); err != nil {
			return v1.TailnetProfile{}, fmt.Errorf("tailscale: create state dir: %w", err)
		}
	}
	m.profiles = append(m.profiles, rec)
	if err := m.saveLocked(); err != nil {
		return v1.TailnetProfile{}, err
	}
	return m.toPublic(rec), nil
}

// Remove deletes an embedded profile and clears it if active.
func (m *Manager) Remove(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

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
	return m.toPublic(*rec), nil
}

// List returns all embedded profiles plus desktop system profiles if tailscaled is present.
func (m *Manager) List() v1.TailnetListResult {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]v1.TailnetProfile, 0, len(m.profiles))
	for _, rec := range m.profiles {
		out = append(out, m.toPublic(rec))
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

func (m *Manager) toPublic(p persistedProfile) v1.TailnetProfile {
	status := "idle"
	active := (p.ID == m.activeID)
	if active {
		status = "connected"
	}
	return v1.TailnetProfile{
		ID:                     p.ID,
		Name:                   p.Name,
		Driver:                 v1.DriverEmbedded,
		Hostname:               p.Hostname,
		ControlURL:             p.ControlURL,
		AcceptRoutes:           p.AcceptRoutes,
		ExitNode:               p.ExitNode,
		ExitNodeAllowLanAccess: p.ExitNodeAllowLanAccess,
		SubnetRoutes:           slices.Clone(p.SubnetRoutes),
		Active:                 active,
		Status:                 status,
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
