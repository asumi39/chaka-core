//go:build windows

package kernelrpc

import "golang.org/x/sys/windows"

var (
	modDNSAPI            = windows.NewLazySystemDLL("dnsapi.dll")
	procDnsFlushResolver = modDNSAPI.NewProc("DnsFlushResolverCache")
)

// FlushSystemDNSCache clears the Windows DNS Client resolver cache after TUN teardown.
// Best-effort and never returns an error.
func FlushSystemDNSCache() {
	_, _, _ = procDnsFlushResolver.Call()
}
