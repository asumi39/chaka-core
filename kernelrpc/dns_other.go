//go:build !darwin

package kernelrpc

// FlushSystemDNSCache is a no-op on non-darwin platforms.
func FlushSystemDNSCache() {}
