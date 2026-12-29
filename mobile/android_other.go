//go:build !(android && cmfa)

package mobile

func registerSocketProtector(_ SocketProtector) {}

func applySystemDNS(_ []string) {}
