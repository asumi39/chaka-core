//go:build !darwin

package sysproxy

// NewPlatformManager returns NoopManager on non-macOS platforms in M1.
func NewPlatformManager() Manager {
	return NoopManager{}
}
