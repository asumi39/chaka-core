//go:build windows

package sysproxy

import "testing"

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
		{"127.0.0.1:7890", "127.0.0.1:7893", false},
		{"", "127.0.0.1:7893", false},
	}
	for _, tc := range cases {
		if got := isMatchingProxyServer(tc.current, tc.want); got != tc.match {
			t.Errorf("isMatchingProxyServer(%q, %q) = %v, want %v", tc.current, tc.want, got, tc.match)
		}
	}
}
