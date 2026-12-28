package tailscale

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

type mockLoginDriver struct {
	authURL     string
	tailnetName string
	ips         []string
	completeCh  chan struct{}
	canceledCh  chan struct{}
	runErr      error
}

func (d *mockLoginDriver) RunInteractiveLogin(ctx context.Context, req LoginRequest, cb LoginCallbacks) (LoginResult, error) {
	if d.authURL != "" && cb.OnAuthURL != nil {
		cb.OnAuthURL(d.authURL)
	}
	if d.runErr != nil {
		return LoginResult{}, d.runErr
	}
	select {
	case <-d.completeCh:
		return LoginResult{
			TailnetName: d.tailnetName,
			IPs:         slices.Clone(d.ips),
		}, nil
	case <-ctx.Done():
		if d.canceledCh != nil {
			close(d.canceledCh)
		}
		return LoginResult{}, ctx.Err()
	}
}

func TestOfficialControlURLValidation(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, NewSystemDriver(&fakeRunner{}))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.AddEmbedded(v1.AddEmbeddedTailnetParams{
		Name:       "Headscale",
		ControlURL: "https://hs.example.com",
	}); err == nil {
		t.Fatalf("expected custom control URL to be rejected")
	}

	prof, err := mgr.AddEmbedded(v1.AddEmbeddedTailnetParams{
		Name:       "Official",
		ControlURL: "https://controlplane.tailscale.com/",
	})
	if err != nil {
		t.Fatalf("expected official control URL to be accepted, got %v", err)
	}
	if prof.ControlURL != "" {
		t.Fatalf("expected normalized empty ControlURL, got %q", prof.ControlURL)
	}
}

func TestOAuthLoginLifecycleAndPersistence(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, NewSystemDriver(&fakeRunner{}))
	if err != nil {
		t.Fatal(err)
	}

	drv := &mockLoginDriver{
		authURL:     "https://login.tailscale.com/a/mock123",
		tailnetName: "alice.ts.net",
		ips:         []string{"100.64.0.42", "fd7a:115c:a1e0::42"},
		completeCh:  make(chan struct{}),
	}
	mgr.SetLoginDriver(drv)

	doneCh := make(chan error, 1)
	prof, err := mgr.StartOAuthLogin(context.Background(), v1.StartTailnetLoginParams{
		AcceptRoutes: true,
	}, "", nil, func(profileID string, loginErr error) {
		doneCh <- loginErr
	})
	if err != nil {
		t.Fatalf("StartOAuthLogin failed: %v", err)
	}
	if prof.Status != "needs_auth" || prof.AuthURL != drv.authURL {
		t.Fatalf("expected needs_auth with authUrl=%q, got status=%q authUrl=%q", drv.authURL, prof.Status, prof.AuthURL)
	}
	if prof.Hostname != "chaka" {
		t.Fatalf("expected default hostname 'chaka', got %q", prof.Hostname)
	}

	// Switching while pending must fail.
	if _, err := mgr.Switch(prof.ID); err == nil {
		t.Fatalf("expected Switch to fail while OAuth login is pending")
	}

	// Complete login in background.
	close(drv.completeCh)
	select {
	case loginErr := <-doneCh:
		if loginErr != nil {
			t.Fatalf("unexpected login completion error: %v", loginErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OAuth completion")
	}

	list := mgr.List()
	if len(list.Profiles) != 1 {
		t.Fatalf("expected 1 profile, got %d", len(list.Profiles))
	}
	got := list.Profiles[0]
	if got.Name != "alice.ts.net" {
		t.Fatalf("expected auto-populated tailnet name alice.ts.net, got %q", got.Name)
	}
	if got.AuthURL != "" || got.Status != "idle" {
		t.Fatalf("expected cleared authUrl and idle status after login, got status=%q authUrl=%q", got.Status, got.AuthURL)
	}
	if !slices.Equal(got.IPs, drv.ips) {
		t.Fatalf("expected ips=%v, got %v", drv.ips, got.IPs)
	}

	if _, err := mgr.Switch(got.ID); err != nil {
		t.Fatalf("Switch after OAuth completion failed: %v", err)
	}

	// Reload manager from disk and confirm persisted state.
	reloaded, err := NewManager(dir, NewSystemDriver(&fakeRunner{}))
	if err != nil {
		t.Fatal(err)
	}
	reloadedList := reloaded.List()
	if len(reloadedList.Profiles) != 1 || reloadedList.Profiles[0].Name != "alice.ts.net" || !slices.Equal(reloadedList.Profiles[0].IPs, drv.ips) {
		t.Fatalf("persisted profile mismatch: %+v", reloadedList.Profiles)
	}
}

func TestOAuthLoginCancelRemovesProfileAndStateDir(t *testing.T) {
	dir := t.TempDir()
	mgr, err := NewManager(dir, NewSystemDriver(&fakeRunner{}))
	if err != nil {
		t.Fatal(err)
	}

	drv := &mockLoginDriver{
		authURL:    "https://login.tailscale.com/a/cancelme",
		completeCh: make(chan struct{}),
		canceledCh: make(chan struct{}),
	}
	mgr.SetLoginDriver(drv)

	prof, err := mgr.StartOAuthLogin(context.Background(), v1.StartTailnetLoginParams{
		Name: "Temp",
	}, "", nil, nil)
	if err != nil {
		t.Fatalf("StartOAuthLogin failed: %v", err)
	}
	stateDir := mgr.StateDir(prof.ID)
	if _, err := os.Stat(stateDir); err != nil {
		t.Fatalf("expected stateDir %s to exist: %v", stateDir, err)
	}

	if err := mgr.CancelOAuthLogin(prof.ID); err != nil {
		t.Fatalf("CancelOAuthLogin failed: %v", err)
	}

	select {
	case <-drv.canceledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected login driver context to be canceled")
	}

	if len(mgr.List().Profiles) != 0 {
		t.Fatalf("expected unauthenticated profile deleted after cancel, got %+v", mgr.List().Profiles)
	}
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Fatalf("expected stateDir deleted after cancel, got err=%v", err)
	}
	if strings.Contains(mgr.ActiveID(), prof.ID) && prof.ID != "" {
		t.Fatalf("expected activeID cleared")
	}
}
