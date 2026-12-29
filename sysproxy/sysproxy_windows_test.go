//go:build windows

package sysproxy

import (
	"testing"
	"unsafe"
)

func TestBuildProxyOverride_DeduplicatesAndAppendsLocal(t *testing.T) {
	got := buildProxyOverride([]string{"localhost", " 127.* ", "LOCALHOST", "", "10.*", "<LOCAL>"})
	want := "localhost;127.*;10.*;<LOCAL>"
	if got != want {
		t.Fatalf("buildProxyOverride() = %q, want %q", got, want)
	}

	gotEmpty := buildProxyOverride(nil)
	if gotEmpty != "<local>" {
		t.Fatalf("buildProxyOverride(nil) = %q, want %q", gotEmpty, "<local>")
	}
}

func TestIsMatchingProxyServer(t *testing.T) {
	cases := []struct {
		current string
		want    string
		match   bool
	}{
		{"127.0.0.1:7893", "127.0.0.1:7893", true},
		{"  127.0.0.1:7893  ", "127.0.0.1:7893", true},
		{"LOCALHOST:7893", "localhost:7893", true},
		{"http=127.0.0.1:7893;https=127.0.0.1:7893", "127.0.0.1:7893", true},
		{"http=127.0.0.1:7893;https=127.0.0.1:7890", "127.0.0.1:7893", false},
		{"http=127.0.0.1:7893;socks=127.0.0.1:7893;", "127.0.0.1:7893", true},
		{"127.0.0.1:7890", "127.0.0.1:7893", false},
		{"http=127.0.0.1:7893;invalid", "127.0.0.1:7893", false},
		{"", "127.0.0.1:7893", false},
	}
	for _, tc := range cases {
		if got := isMatchingProxyServer(tc.current, tc.want); got != tc.match {
			t.Errorf("isMatchingProxyServer(%q, %q) = %v, want %v", tc.current, tc.want, got, tc.match)
		}
	}
}

func TestWininetPerConnStructLayout64Bit(t *testing.T) {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		t.Skip("layout assertion applies to 64-bit Windows")
	}
	if got := unsafe.Sizeof(internetPerConnOption{}); got != 16 {
		t.Fatalf("sizeof(internetPerConnOption) = %d, want 16", got)
	}
	if got := unsafe.Offsetof(internetPerConnOption{}.Value); got != 8 {
		t.Fatalf("offsetof(internetPerConnOption.Value) = %d, want 8", got)
	}
	if got := unsafe.Sizeof(internetPerConnOptionList{}); got != 32 {
		t.Fatalf("sizeof(internetPerConnOptionList) = %d, want 32", got)
	}
	if got := unsafe.Offsetof(internetPerConnOptionList{}.Options); got != 24 {
		t.Fatalf("offsetof(internetPerConnOptionList.Options) = %d, want 24", got)
	}
}
