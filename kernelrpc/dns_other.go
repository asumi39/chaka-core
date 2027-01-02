//go:build !darwin && !windows && !linux

package kernelrpc

// FlushSystemDNSCache is a no-op on other platforms.
func FlushSystemDNSCache() {}
