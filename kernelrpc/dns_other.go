//go:build !darwin && !windows

package kernelrpc

// FlushSystemDNSCache is a no-op on other platforms.
func FlushSystemDNSCache() {}
