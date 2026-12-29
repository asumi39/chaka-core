//go:build android && cmfa

package mobile

import (
	"syscall"

	"github.com/metacubex/mihomo/component/dialer"
	"github.com/metacubex/mihomo/dns"
)

func registerSocketProtector(p SocketProtector) {
	if p == nil {
		dialer.DefaultSocketHook = nil
		return
	}
	dialer.DefaultSocketHook = func(_, _ string, conn syscall.RawConn) error {
		return conn.Control(func(fd uintptr) {
			_ = p.Protect(int(fd))
		})
	}
}

func applySystemDNS(servers []string) {
	dns.UpdateSystemDNS(servers)
	dns.FlushCacheWithDefaultResolver()
}
