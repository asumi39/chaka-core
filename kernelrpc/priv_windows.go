//go:build windows

package kernelrpc

import "golang.org/x/sys/windows"

// IsPrivileged reports whether the current process token is elevated (Administrator/SYSTEM).
func IsPrivileged() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}
