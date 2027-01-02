package diaglog

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

const (
	DefaultDesktopCapacity = 1000
	DefaultMobileCapacity  = 400
	DefaultTailLimit       = 200
	MaxTailLimit           = 1000
	maxMessageBytes        = 1024

	LevelDebug = "debug"
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"

	timeLayout = "2006-01-02T15:04:05.000Z"
)

// NormalizeLevel maps user/external level strings onto canonical lowercase levels.
func NormalizeLevel(raw string) (string, int32, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return LevelDebug, 0, true
	case "info":
		return LevelInfo, 1, true
	case "warn", "warning":
		return LevelWarn, 2, true
	case "error", "err":
		return LevelError, 3, true
	default:
		return "", 0, false
	}
}

func levelFromRank(rank int32) string {
	switch rank {
	case 0:
		return LevelDebug
	case 1:
		return LevelInfo
	case 2:
		return LevelWarn
	default:
		return LevelError
	}
}

func normalizeSource(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "core"
	}
	return s
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return s[:maxBytes]
	}
	cut := maxBytes - 3
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// Store is a bounded, lock-protected ring buffer of structured log entries.
// Level gating uses an atomic rank so mihomo's noisy logs can be filtered
// without touching mihomo's unsynchronized global log level variable.
type Store struct {
	capacity int
	minLevel atomic.Int32

	mu      sync.Mutex
	entries []v1.LogEntry
	head    int
	count   int
	seq     uint64
}

// NewStore creates a Store with the given entry capacity and initial level.
func NewStore(capacity int, initialLevel string) *Store {
	if capacity <= 0 {
		capacity = DefaultDesktopCapacity
	}
	_, rank, ok := NormalizeLevel(initialLevel)
	if !ok {
		rank = 1 // info
	}
	s := &Store{
		capacity: capacity,
		entries:  make([]v1.LogEntry, capacity),
	}
	s.minLevel.Store(rank)
	return s
}

// SetLevel updates the minimum captured level atomically.
func (s *Store) SetLevel(level string) (string, error) {
	norm, rank, ok := NormalizeLevel(level)
	if !ok {
		return "", fmt.Errorf("invalid log level %q (want debug, info, warn, error)", level)
	}
	s.minLevel.Store(rank)
	return norm, nil
}

// Level returns the current canonical minimum level string.
func (s *Store) Level() string {
	return levelFromRank(s.minLevel.Load())
}

// Append redacts, truncates, and stores a log entry with current UTC timestamp.
func (s *Store) Append(level, source, message string) {
	normLvl, rank, ok := NormalizeLevel(level)
	if !ok {
		normLvl, rank = LevelInfo, 1
	}
	src := normalizeSource(source)
	minRank := s.minLevel.Load()
	if src == "mihomo" {
		if rank < minRank {
			return
		}
	} else if rank == 0 && minRank > 0 {
		return
	}

	cleaned := truncateUTF8(Redact(message), maxMessageBytes)
	if cleaned == "" {
		return
	}
	ts := time.Now().UTC().Format(timeLayout)
	s.push(v1.LogEntry{
		Time:    ts,
		Level:   normLvl,
		Source:  src,
		Message: cleaned,
	})
}

// AppendRaw merges an externally timestamped entry (e.g. from the privileged
// kernel helper) into the local ring buffer with a local monotonic Seq.
func (s *Store) AppendRaw(entry v1.LogEntry) {
	normLvl, _, ok := NormalizeLevel(entry.Level)
	if !ok {
		normLvl = LevelInfo
	}
	src := normalizeSource(entry.Source)
	cleaned := truncateUTF8(Redact(entry.Message), maxMessageBytes)
	if cleaned == "" {
		return
	}
	ts := strings.TrimSpace(entry.Time)
	if ts == "" {
		ts = time.Now().UTC().Format(timeLayout)
	}
	s.push(v1.LogEntry{
		Time:    ts,
		Level:   normLvl,
		Source:  src,
		Message: cleaned,
	})
}

func (s *Store) push(entry v1.LogEntry) {
	s.mu.Lock()
	s.seq++
	entry.Seq = s.seq
	if s.count < s.capacity {
		idx := (s.head + s.count) % s.capacity
		s.entries[idx] = entry
		s.count++
	} else {
		s.entries[s.head] = entry
		s.head = (s.head + 1) % s.capacity
	}
	s.mu.Unlock()
}

// Tail returns structured entries newer than afterSeq.
// When afterSeq == 0, it returns up to the newest `limit` entries (chronological order).
// When afterSeq > 0, it returns up to `limit` entries chronologically after afterSeq.
func (s *Store) Tail(afterSeq uint64, limit int, levelFilter, sourceFilter string) (entries []v1.LogEntry, nextSeq uint64, dropped uint64) {
	if limit <= 0 {
		limit = DefaultTailLimit
	} else if limit > MaxTailLimit {
		limit = MaxTailLimit
	}

	var wantLevel string
	if strings.TrimSpace(levelFilter) != "" {
		if norm, _, ok := NormalizeLevel(levelFilter); ok {
			wantLevel = norm
		}
	}
	wantSource := strings.ToLower(strings.TrimSpace(sourceFilter))

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.count == 0 {
		return []v1.LogEntry{}, s.seq, 0
	}

	oldestSeq := s.entries[s.head].Seq
	if afterSeq > 0 && oldestSeq > afterSeq+1 {
		dropped = oldestSeq - (afterSeq + 1)
	}

	matched := make([]v1.LogEntry, 0, min(s.count, limit))
	for i := 0; i < s.count; i++ {
		e := s.entries[(s.head+i)%s.capacity]
		if e.Seq <= afterSeq {
			continue
		}
		if wantLevel != "" && e.Level != wantLevel {
			continue
		}
		if wantSource != "" && e.Source != wantSource {
			continue
		}
		matched = append(matched, e)
	}

	if len(matched) == 0 {
		return []v1.LogEntry{}, s.seq, dropped
	}
	if len(matched) > limit {
		if afterSeq == 0 {
			matched = matched[len(matched)-limit:]
		} else {
			matched = matched[:limit]
		}
	}
	nextSeq = matched[len(matched)-1].Seq
	out := make([]v1.LogEntry, len(matched))
	copy(out, matched)
	return out, nextSeq, dropped
}

// Clear discards all buffered entries while preserving the monotonic sequence counter.
func (s *Store) Clear() {
	s.mu.Lock()
	clear(s.entries)
	s.head = 0
	s.count = 0
	s.mu.Unlock()
}

// StdLogWriter returns an io.Writer suitable for teeing Go's standard `log` output
// into the Store under the specified source name.
func (s *Store) StdLogWriter(source string) io.Writer {
	return &stdLogWriter{
		store:  s,
		source: normalizeSource(source),
	}
}

type stdLogWriter struct {
	store  *Store
	source string
	mu     sync.Mutex
	buf    bytes.Buffer
}

func (w *stdLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		data := w.buf.Bytes()
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := string(data[:idx])
		w.buf.Next(idx + 1)
		w.emitLine(line)
	}
	return len(p), nil
}

func (w *stdLogWriter) emitLine(raw string) {
	msg := stripStdLogPrefix(strings.TrimRight(raw, "\r"))
	if msg == "" {
		return
	}
	lower := strings.ToLower(msg)
	level := LevelInfo
	switch {
	case strings.Contains(lower, "error") || strings.Contains(lower, "fail") || strings.Contains(lower, "panic"):
		level = LevelError
	case strings.Contains(lower, "warn"):
		level = LevelWarn
	}
	w.store.Append(level, w.source, msg)
}

// stripStdLogPrefix strips standard Go `log` prefixes such as `2027/01/02 15:30:01 `.
func stripStdLogPrefix(line string) string {
	s := strings.TrimSpace(line)
	if len(s) >= 20 && s[4] == '/' && s[7] == '/' && s[10] == ' ' && s[13] == ':' && s[16] == ':' && s[19] == ' ' {
		return strings.TrimSpace(s[20:])
	}
	if len(s) >= 20 && s[4] == '-' && s[7] == '-' && s[10] == 'T' && s[13] == ':' && s[16] == ':' {
		if sp := strings.IndexByte(s, ' '); sp > 0 {
			return strings.TrimSpace(s[sp+1:])
		}
	}
	return s
}
