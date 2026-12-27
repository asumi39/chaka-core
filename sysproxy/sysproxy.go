// Package sysproxy configures OS-level HTTP/HTTPS/SOCKS system proxy settings
// so desktop clients work cleanly without requiring privileged TUN mode.
package sysproxy

// DefaultMixedPort matches cdn.asumi.xyz frame.asumi.yaml mixed-port.
const DefaultMixedPort = 7893

// Manager controls OS-level system proxy state with crash recovery and Proxy Guard support.
type Manager interface {
	Enable(host string, port int, bypass []string) error
	Disable() error
	DisableServices(services []string) error
	TouchedServices() []string
	EnsureApplied(host string, port int, bypass []string) (bool, error)
}

// NoopManager is used in tests, headless stubs, and mobile builds.
type NoopManager struct{}

func (NoopManager) Enable(host string, port int, bypass []string) error { return nil }
func (NoopManager) Disable() error                                      { return nil }
func (NoopManager) DisableServices(services []string) error             { return nil }
func (NoopManager) TouchedServices() []string                           { return nil }
func (NoopManager) EnsureApplied(host string, port int, bypass []string) (bool, error) {
	return false, nil
}

// DefaultBypassDomains returns safe local bypass entries.
// When systemTailscale is true, Tailscale CGNAT and MagicDNS stay out of the system proxy.
func DefaultBypassDomains(systemTailscale bool) []string {
	base := []string{
		"localhost",
		"127.0.0.1",
		"::1",
		"*.local",
		"169.254/16",
	}
	if systemTailscale {
		base = append(base, "100.64.0.0/10", "*.ts.net")
	}
	return base
}
