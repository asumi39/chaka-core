package diaglog

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   "GET https://example.com/sub/abc123SECRET/diag/ping?token=tok999&auth_key=k1",
			want: "GET https://example.com/sub/<redacted>/diag/ping?token=<redacted>&auth_key=<redacted>",
		},
		{
			in:   "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.foo.bar",
			want: "Authorization: <redacted>",
		},
		{
			in:   "tailscale authKey=tskey-auth-k123456-ABCDEF password=pw secret=sec key=mykey",
			want: "tailscale authKey=<redacted> password=<redacted> secret=<redacted> key=<redacted>",
		},
		{
			in:   "raw tskey-api-987654_xyz token leaked",
			want: "raw tskey-<redacted> token leaked",
		},
		{
			in:   "bearer my-secret-token-value",
			want: "bearer <redacted>",
		},
	}
	for _, tc := range cases {
		got := Redact(tc.in)
		if got != tc.want {
			t.Errorf("Redact(%q)\ngot:  %q\nwant: %q", tc.in, got, tc.want)
		}
		if strings.Contains(got, "abc123SECRET") || strings.Contains(got, "tok999") || strings.Contains(got, "eyJhbGci") || strings.Contains(got, "987654") {
			t.Errorf("Redact(%q) leaked secret in %q", tc.in, got)
		}
	}
}

func TestStoreRingWrapAndDropped(t *testing.T) {
	s := NewStore(5, "info")
	for i := 1; i <= 8; i++ {
		s.Append("info", "core", fmt.Sprintf("msg-%d", i))
	}

	// afterSeq == 0 returns newest limit entries in chronological order
	got, nextSeq, dropped := s.Tail(0, 3, "", "")
	if dropped != 0 {
		t.Fatalf("expected dropped=0 for afterSeq=0, got %d", dropped)
	}
	if len(got) != 3 || got[0].Message != "msg-6" || got[2].Message != "msg-8" || nextSeq != 8 {
		t.Fatalf("unexpected tail(0,3): len=%d nextSeq=%d got=%+v", len(got), nextSeq, got)
	}

	// afterSeq == 1 misses entries 2 and 3 (oldest buffered is 4)
	got2, nextSeq2, dropped2 := s.Tail(1, 10, "", "")
	if dropped2 != 2 {
		t.Fatalf("expected dropped=2, got %d", dropped2)
	}
	if len(got2) != 5 || got2[0].Seq != 4 || got2[4].Seq != 8 || nextSeq2 != 8 {
		t.Fatalf("unexpected tail(1,10): %+v next=%d", got2, nextSeq2)
	}

	// afterSeq == 8 returns empty with nextSeq == 8
	got3, nextSeq3, dropped3 := s.Tail(8, 10, "", "")
	if len(got3) != 0 || nextSeq3 != 8 || dropped3 != 0 {
		t.Fatalf("unexpected empty tail: %+v next=%d dropped=%d", got3, nextSeq3, dropped3)
	}
}

func TestStoreFiltersAndMihomoLevelGating(t *testing.T) {
	s := NewStore(20, "warn")
	s.Append("debug", "core", "core debug dropped")
	s.Append("info", "core", "core info kept")
	s.Append("info", "mihomo", "mihomo info dropped")
	s.Append("warning", "mihomo", "mihomo warn kept")
	s.Append("error", "tailscale", "ts error kept")

	all, _, _ := s.Tail(0, 50, "", "")
	if len(all) != 3 {
		t.Fatalf("expected 3 entries at warn level, got %+v", all)
	}
	if all[1].Level != LevelWarn || all[1].Source != "mihomo" {
		t.Fatalf("expected warning normalized to warn: %+v", all[1])
	}

	onlyErr, _, _ := s.Tail(0, 50, "error", "")
	if len(onlyErr) != 1 || onlyErr[0].Source != "tailscale" {
		t.Fatalf("unexpected error filter: %+v", onlyErr)
	}

	onlyCore, _, _ := s.Tail(0, 50, "", "core")
	if len(onlyCore) != 1 || onlyCore[0].Message != "core info kept" {
		t.Fatalf("unexpected source filter: %+v", onlyCore)
	}

	if _, err := s.SetLevel("verbose"); err == nil {
		t.Fatalf("expected invalid level error")
	}
	norm, err := s.SetLevel("DEBUG")
	if err != nil || norm != "debug" || s.Level() != "debug" {
		t.Fatalf("SetLevel(DEBUG) failed: norm=%q err=%v cur=%q", norm, err, s.Level())
	}
	s.Append("debug", "mihomo", "mihomo debug now kept")
	got, _, _ := s.Tail(0, 50, "debug", "mihomo")
	if len(got) != 1 || got[0].Message != "mihomo debug now kept" {
		t.Fatalf("expected mihomo debug captured after SetLevel(debug), got %+v", got)
	}
}

func TestStoreClearAndStdLogWriter(t *testing.T) {
	s := NewStore(20, "info")
	w := s.StdLogWriter("core")
	_, _ = w.Write([]byte("2027/01/02 15:30:01 engine: partial "))
	_, _ = w.Write([]byte("connect ok\n2027/01/02 15:30:02 proxy failed: timeout\n"))
	_, _ = w.Write([]byte("2027-01-02T15:30:03Z warning: retrying\n"))

	entries, seq, _ := s.Tail(0, 20, "", "")
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries from StdLogWriter, got %+v", entries)
	}
	if entries[0].Level != LevelInfo || entries[0].Message != "engine: partial connect ok" {
		t.Fatalf("unexpected entry 0: %+v", entries[0])
	}
	if entries[1].Level != LevelError {
		t.Fatalf("expected error level for failed line: %+v", entries[1])
	}
	if entries[2].Level != LevelWarn {
		t.Fatalf("expected warn level for warning line: %+v", entries[2])
	}

	s.Clear()
	after, afterSeq, _ := s.Tail(0, 20, "", "")
	if len(after) != 0 || afterSeq != seq {
		t.Fatalf("expected cleared empty store with preserved seq=%d, got len=%d seq=%d", seq, len(after), afterSeq)
	}
	s.Append("info", "core", "post-clear")
	post, postSeq, _ := s.Tail(0, 20, "", "")
	if len(post) != 1 || postSeq != seq+1 {
		t.Fatalf("expected monotonic seq %d, got %+v", seq+1, post)
	}
}

func TestStoreConcurrentAccess(t *testing.T) {
	s := NewStore(64, "info")
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				s.Append("info", "mihomo", fmt.Sprintf("g=%d i=%d token=secret%d", id, i, i))
				if i%25 == 0 {
					_, _, _ = s.Tail(0, 20, "", "")
				}
				if i%50 == 0 {
					_, _ = s.SetLevel("debug")
					_, _ = s.SetLevel("warn")
				}
			}
		}(g)
	}
	wg.Wait()
	entries, _, _ := s.Tail(0, 100, "", "")
	if len(entries) > 64 {
		t.Fatalf("buffer exceeded capacity: %d", len(entries))
	}
}
