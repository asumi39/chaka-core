package engine

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/asumi39/chaka-core/diaglog"
	"github.com/asumi39/chaka-core/kernelrpc"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

type remoteLogPuller interface {
	PullRemoteLogs(afterSeq uint64, limit int) ([]kernelrpc.LogEntry, uint64, error)
}

type remoteLogLevelSetter interface {
	SetRemoteLogLevel(level string)
}

func (c *Controller) logf(level, source, format string, args ...any) {
	if c == nil || c.logStore == nil {
		return
	}
	c.logStore.Append(level, source, fmt.Sprintf(format, args...))
}

// LogsTail merges any new remote helper logs and returns buffered entries plus RuntimeStats.
func (c *Controller) LogsTail(p v1.LogsTailParams) v1.LogsResult {
	if c.logStore == nil {
		return v1.LogsResult{
			Entries:  []v1.LogEntry{},
			LogLevel: diaglog.LevelInfo,
			Stats:    c.RuntimeStats(),
		}
	}
	if puller, ok := c.kernel.(remoteLogPuller); ok {
		c.pullRemoteHelperLogs(puller)
	}
	entries, nextSeq, dropped := c.logStore.Tail(p.AfterSeq, p.Limit, p.Level, p.Source)
	return v1.LogsResult{
		Entries:  entries,
		NextSeq:  nextSeq,
		Dropped:  dropped,
		LogLevel: c.logStore.Level(),
		Stats:    c.RuntimeStats(),
	}
}

func (c *Controller) pullRemoteHelperLogs(puller remoteLogPuller) {
	c.remoteLogMu.Lock()
	defer c.remoteLogMu.Unlock()
	entries, nextSeq, err := puller.PullRemoteLogs(c.remoteLogSeq, 200)
	if err != nil {
		return
	}
	for _, e := range entries {
		c.logStore.AppendRaw(v1.LogEntry{
			Time:    e.Time,
			Level:   e.Level,
			Source:  e.Source,
			Message: e.Message,
		})
	}
	if nextSeq > c.remoteLogSeq {
		c.remoteLogSeq = nextSeq
	}
}

// LogsClear clears buffered diagnostic entries while keeping sequence numbers monotonic.
func (c *Controller) LogsClear() {
	if c.logStore != nil {
		c.logStore.Clear()
	}
}

// SetLogLevel updates the minimum captured log level atomically and propagates it to the helper if active.
func (c *Controller) SetLogLevel(level string) (string, error) {
	if c.logStore == nil {
		return diaglog.LevelInfo, nil
	}
	norm, err := c.logStore.SetLevel(level)
	if err != nil {
		return "", err
	}
	if setter, ok := c.kernel.(remoteLogLevelSetter); ok {
		setter.SetRemoteLogLevel(norm)
	}
	c.logf(diaglog.LevelInfo, "core", "log level set to %s", norm)
	return norm, nil
}

// RuntimeStats collects lightweight Go runtime and traffic counters for debug consoles.
func (c *Controller) RuntimeStats() *v1.RuntimeStats {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	up, down, conns := TrafficStats()
	uptime := int64(0)
	if !c.startedAt.IsZero() {
		uptime = int64(time.Since(c.startedAt).Seconds())
		if uptime < 0 {
			uptime = 0
		}
	}
	return &v1.RuntimeStats{
		CoreVersion:    CoreVersion,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		PID:            os.Getpid(),
		UptimeSeconds:  uptime,
		HeapAllocBytes: int64(ms.HeapAlloc),
		HeapSysBytes:   int64(ms.HeapSys),
		NumGC:          int64(ms.NumGC),
		Goroutines:     int64(runtime.NumGoroutine()),
		GOMAXPROCS:     int64(runtime.GOMAXPROCS(0)),
		UploadBytes:    up,
		DownloadBytes:  down,
		Connections:    conns,
		MobileMode:     c.mobileMode,
	}
}

// Close releases background log-bridge subscriptions cleanly.
func (c *Controller) Close() {
	if c == nil {
		return
	}
	if c.stopLogBridge != nil {
		c.stopLogBridge()
		c.stopLogBridge = nil
	}
}

// helperPullTimeout bounds helper log reads so UI polling never stalls on an offline helper.
func pullRemoteWithTimeout(remote *kernelrpc.Client, afterSeq uint64, limit int) (kernelrpc.LogsResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	return remote.Logs(ctx, afterSeq, limit)
}
