//go:build !darwin && !windows && !linux

package sysproxy

// NewPlatformManager returns NoopManager on non-macOS/non-Windows platforms.
func NewPlatformManager() Manager {
	return NoopManager{}
}
