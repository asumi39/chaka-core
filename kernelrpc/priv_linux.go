//go:build linux

package kernelrpc

import (
	"os"
	"strconv"
	"strings"
)

const capNetAdminBit = uint64(1) << 12

// IsPrivileged reports whether the process runs as root or holds CAP_NET_ADMIN
// in its effective Linux capability set (e.g. systemd AmbientCapabilities).
func IsPrivileged() bool {
	if os.Geteuid() == 0 {
		return true
	}
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	return hasCapNetAdminFromStatus(string(raw))
}

func hasCapNetAdminFromStatus(statusText string) bool {
	for _, line := range strings.Split(statusText, "\n") {
		if !strings.HasPrefix(line, "CapEff:") {
			continue
		}
		hexVal := strings.TrimSpace(strings.TrimPrefix(line, "CapEff:"))
		if hexVal == "" {
			return false
		}
		caps, err := strconv.ParseUint(hexVal, 16, 64)
		if err != nil {
			return false
		}
		return caps&capNetAdminBit != 0
	}
	return false
}
