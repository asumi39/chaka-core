//go:build darwin

package kernelrpc

import (
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func connPeerUID(conn net.Conn) (int, bool) {
	uc, ok := conn.(*net.UnixConn)
	if !ok || uc == nil {
		return -1, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return -1, false
	}
	var (
		uid   int
		valid bool
	)
	ctrlErr := raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		if err != nil {
			return
		}
		uid = int(int32(cred.Uid))
		valid = true
	})
	if ctrlErr != nil || !valid {
		return -1, false
	}
	return uid, true
}

func statDirUID(path string) (int, bool) {
	info, err := os.Lstat(path)
	if err != nil {
		return -1, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return -1, false
	}
	return int(int32(st.Uid)), true
}
