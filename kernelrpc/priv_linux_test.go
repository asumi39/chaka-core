//go:build linux

package kernelrpc

import "testing"

func TestHasCapNetAdminFromStatus(t *testing.T) {
	withCap := "Name:\tchaka-daemon\nCapPrm:\t0000000000001400\nCapEff:\t0000000000001400\n"
	if !hasCapNetAdminFromStatus(withCap) {
		t.Fatalf("expected CapEff=0x1400 (CAP_NET_BIND_SERVICE|CAP_NET_ADMIN) to return true")
	}

	onlyBind := "Name:\tchaka-daemon\nCapEff:\t0000000000000400\n"
	if hasCapNetAdminFromStatus(onlyBind) {
		t.Fatalf("expected CapEff=0x0400 (only CAP_NET_BIND_SERVICE) to return false")
	}

	empty := "Name:\tchaka-daemon\n"
	if hasCapNetAdminFromStatus(empty) {
		t.Fatalf("expected missing CapEff to return false")
	}

	bad := "Name:\tchaka-daemon\nCapEff:\tnot-hex\n"
	if hasCapNetAdminFromStatus(bad) {
		t.Fatalf("expected invalid CapEff hex to return false")
	}
}
