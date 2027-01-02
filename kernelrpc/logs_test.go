package kernelrpc

import (
	"encoding/json"
	"testing"
)

type fakeLogSink struct {
	level   string
	entries []LogEntry
	nextSeq uint64
}

func (f *fakeLogSink) Tail(afterSeq uint64, limit int) ([]LogEntry, uint64, string) {
	var out []LogEntry
	for _, e := range f.entries {
		if e.Seq > afterSeq {
			out = append(out, e)
		}
	}
	return out, f.nextSeq, f.level
}

func (f *fakeLogSink) SetLevel(level string) (string, error) {
	f.level = level
	return level, nil
}

func (f *fakeLogSink) Append(level, source, msg string) {
	f.nextSeq++
	f.entries = append(f.entries, LogEntry{
		Seq:     f.nextSeq,
		Time:    "2027-01-02T15:30:00.000Z",
		Level:   level,
		Source:  source,
		Message: msg,
	})
}

func TestKernelRPCLogsAndSetLogLevel(t *testing.T) {
	sink := &fakeLogSink{level: "info"}
	srv := NewServer(newFakeKernel(), "v1.19.36", "0.2.0", t.TempDir(), -1)
	srv.SetLogSink(sink)
	sink.Append("info", "helper", "ready")

	reqRaw, _ := json.Marshal(Request{ID: "1", Version: ProtocolVersion, Method: "kernel.logs", Params: json.RawMessage(`{"afterSeq":0,"limit":10}`)})
	resp := srv.Dispatch(reqRaw)
	if resp.Error != nil {
		t.Fatalf("kernel.logs failed: %+v", resp.Error)
	}
	var out LogsResult
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		t.Fatalf("decode LogsResult: %v", err)
	}
	if len(out.Entries) != 1 || out.Entries[0].Message != "ready" || out.NextSeq != 1 || out.LogLevel != "info" {
		t.Fatalf("unexpected LogsResult: %+v", out)
	}

	setRaw, _ := json.Marshal(Request{ID: "2", Version: ProtocolVersion, Method: "kernel.setLogLevel", Params: json.RawMessage(`{"level":"debug"}`)})
	setResp := srv.Dispatch(setRaw)
	if setResp.Error != nil {
		t.Fatalf("kernel.setLogLevel failed: %+v", setResp.Error)
	}
	if sink.level != "debug" {
		t.Fatalf("expected sink level debug, got %q", sink.level)
	}
}
