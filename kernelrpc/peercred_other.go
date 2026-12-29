//go:build !darwin && !linux

package kernelrpc

import "net"

func connPeerUID(_ net.Conn) (int, bool) {
	return -1, false
}

func statDirUID(_ string) (int, bool) {
	return -1, false
}
