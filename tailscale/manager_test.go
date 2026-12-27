package tailscale

import (
	"fmt"
	"path/filepath"
	"testing"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

type fakeRunner struct {
	available bool
	switched  string
	listOut   string
}

func (f *fakeRunner) LookPath(file string) (string, error) {
	if !f.available {
		return "", fmt.Errorf("not found")
	}
	return "/usr/local/bin/" + file, nil
}

func (f *fakeRunner) Run(name string, args ...string) ([]byte, error) {
	if len(args) >= 2 && args[0] == "switch" && args[1] == "--list" {
		return []byte(f.listOut), nil
	}
	if len(args) >= 2 && args[0] == "switch" {
		f.switched = args[1]
		return []byte("Success"), nil
	}
	return nil, fmt.Errorf("unexpected cmd: %s %v", name, args)
}

func TestManagerMutualExclusionAndIsolation(t *testing.T) {
	dir := t.TempDir()
	fr := &fakeRunner{
		available: true,
		listOut:   "ID    Tailnet                Account\n1234  corp.ts.net            alice@corp.com*\n",
	}
	mgr, err := NewManager(dir, NewSystemDriver(fr))
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}

	home, err := mgr.AddEmbedded(v1.AddEmbeddedTailnetParams{Name: "Home", Hostname: "chaka-mac"})
	if err != nil {
		t.Fatalf("AddEmbedded Home failed: %v", err)
	}
	lab, err := mgr.AddEmbedded(v1.AddEmbeddedTailnetParams{Name: "Lab", ControlURL: "https://hs.example.com"})
	if err != nil {
		t.Fatalf("AddEmbedded Lab failed: %v", err)
	}

	if mgr.StateDir(home.ID) == mgr.StateDir(lab.ID) {
		t.Fatalf("embedded profiles must have isolated state directories")
	}
	if filepath.Dir(mgr.StateDir(home.ID)) != filepath.Join(dir, "tailnets") {
		t.Fatalf("unexpected state dir layout: %s", mgr.StateDir(home.ID))
	}

	// Activate Home
	ov, err := mgr.Switch(home.ID)
	if err != nil || ov == nil || ov.Driver != "embedded" || ov.ID != home.ID {
		t.Fatalf("Switch(Home) failed: ov=%+v err=%v", ov, err)
	}

	// Switch to Lab -> strictly 1 active
	if _, err := mgr.Switch(lab.ID); err != nil {
		t.Fatalf("Switch(Lab) failed: %v", err)
	}
	activeCount := 0
	for _, p := range mgr.List().Profiles {
		if p.Active {
			activeCount++
			if p.ID != lab.ID {
				t.Fatalf("expected only Lab active, got %s", p.ID)
			}
		}
	}
	if activeCount != 1 {
		t.Fatalf("expected exactly 1 active profile, got %d", activeCount)
	}

	// Switch to system tailscaled profile -> deactivates embedded Lab and calls CLI
	ov, err = mgr.Switch("sys:1234")
	if err != nil || ov == nil || ov.Driver != "system" {
		t.Fatalf("Switch(sys:1234) failed: ov=%+v err=%v", ov, err)
	}
	if fr.switched != "1234" {
		t.Fatalf("expected system driver switch 1234, got %q", fr.switched)
	}

	if err := mgr.Disconnect(); err != nil {
		t.Fatalf("Disconnect failed: %v", err)
	}
	if mgr.ActiveID() != "" || mgr.ActiveOverlay() != nil {
		t.Fatalf("expected no active tailnet after disconnect")
	}
}
