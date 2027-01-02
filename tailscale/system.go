package tailscale

import (
	"os/exec"
	"runtime"
	"strings"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

const systemPrefix = "sys:"

// CommandRunner abstracts tailscale CLI execution for testing and portability.
type CommandRunner interface {
	LookPath(file string) (string, error)
	Run(name string, args ...string) ([]byte, error)
}

type osRunner struct{}

func (osRunner) LookPath(file string) (string, error) { return exec.LookPath(file) }
func (osRunner) Run(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// SystemDriver integrates optionally with a desktop host's tailscaled daemon.
// It is never used on Android or iOS, where only EmbeddedDriver runs.
type SystemDriver struct {
	runner CommandRunner
}

// NewSystemDriver returns a SystemDriver backed by runner (or OS exec if nil).
func NewSystemDriver(runner CommandRunner) *SystemDriver {
	if runner == nil {
		runner = osRunner{}
	}
	return &SystemDriver{runner: runner}
}

// Available reports whether the host tailscale CLI is installed.
func (s *SystemDriver) Available() bool {
	if runtime.GOOS == "ios" || runtime.GOOS == "android" {
		return false
	}
	_, err := s.runner.LookPath("tailscale")
	return err == nil
}

// ListProfiles parses `tailscale switch --list` into TailnetProfile entries.
func (s *SystemDriver) ListProfiles() []v1.TailnetProfile {
	out, err := s.runner.Run("tailscale", "switch", "--list")
	if err != nil {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	profiles := make([]v1.TailnetProfile, 0, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if strings.EqualFold(fields[0], "ID") {
			continue
		}
		id := fields[0]
		label := fields[len(fields)-1]
		label = strings.TrimSuffix(label, "*")
		profiles = append(profiles, v1.TailnetProfile{
			ID:     systemPrefix + id,
			Name:   label,
			Driver: v1.DriverSystem,
			Status: "idle",
		})
	}
	return profiles
}

// Switch switches the desktop tailscaled daemon to the given raw profile ID.
func (s *SystemDriver) Switch(rawID string) error {
	_, err := s.runner.Run("tailscale", "switch", rawID)
	return err
}
