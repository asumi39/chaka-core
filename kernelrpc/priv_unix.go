//go:build !windows && !linux

package kernelrpc

import "os"

// IsPrivileged reports whether the current process has elevated OS privileges (root).
func IsPrivileged() bool {
	return os.Geteuid() == 0
}
