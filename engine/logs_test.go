package engine

import (
	"encoding/json"
	"testing"

	"github.com/asumi39/chaka-core/diaglog"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

func TestControllerLogsAndRuntimeStats(t *testing.T) {
	store := diaglog.NewStore(50, diaglog.LevelInfo)
	ctrl, err := NewController(Options{
		DataDir:  t.TempDir(),
		Kernel:   NewStubKernel(),
		LogStore: store,
	})
	if err != nil {
		t.Fatalf("NewController failed: %v", err)
	}
	defer ctrl.Close()

	ctrl.logf(diaglog.LevelInfo, "core", "connected token=topsecretvalue")
	ctrl.logf(diaglog.LevelDebug, "core", "debug hidden at info level")

	res := ctrl.LogsTail(v1.LogsTailParams{Limit: 50})
	if res.LogLevel != "info" {
		t.Fatalf("expected info log level, got %q", res.LogLevel)
	}
	if res.Stats == nil || res.Stats.CoreVersion != CoreVersion || res.Stats.PID <= 0 {
		t.Fatalf("unexpected RuntimeStats: %+v", res.Stats)
	}
	if len(res.Entries) == 0 {
		t.Fatalf("expected at least one log entry")
	}
	raw, _ := json.Marshal(res)
	if contains := string(raw); contains == "" {
		t.Fatalf("empty JSON")
	}
	for _, e := range res.Entries {
		if e.Message == "debug hidden at info level" {
			t.Fatalf("debug entry leaked while level=info")
		}
		if e.Message == "connected token=topsecretvalue" {
			t.Fatalf("secret leaked in log entry: %+v", e)
		}
	}

	lvl, err := ctrl.SetLogLevel("debug")
	if err != nil || lvl != "debug" {
		t.Fatalf("SetLogLevel(debug) failed: lvl=%q err=%v", lvl, err)
	}
	ctrl.logf(diaglog.LevelDebug, "core", "debug visible now")
	delta := ctrl.LogsTail(v1.LogsTailParams{AfterSeq: res.NextSeq, Limit: 50})
	found := false
	for _, e := range delta.Entries {
		if e.Level == "debug" && e.Message == "debug visible now" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected debug entry after SetLogLevel(debug), got %+v", delta.Entries)
	}

	ctrl.LogsClear()
	cleared := ctrl.LogsTail(v1.LogsTailParams{Limit: 50})
	if len(cleared.Entries) != 0 {
		t.Fatalf("expected empty logs after clear, got %+v", cleared.Entries)
	}
}
