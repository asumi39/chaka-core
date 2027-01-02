// Package mobile provides the gomobile-compatible FFI surface for Android (.aar)
// and future iOS (.xcframework) NEPacketTunnelProvider extensions.
package mobile

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/asumi39/chaka-core/diaglog"
	"github.com/asumi39/chaka-core/engine"
	"github.com/asumi39/chaka-core/ipc"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

const (
	// DefaultIOSMemoryLimitMB keeps a calibrated ~36 MiB soft safety cushion below
	// Apple's 50 MiB Jetsam ceiling (accounting for ~10-12 MiB Mach/Swift/ObjC overhead).
	DefaultIOSMemoryLimitMB int64 = 36
)

// StateCallback receives serialized StateSnapshot JSON updates on mobile hosts.
type StateCallback interface {
	OnState(snapshotJSON string)
}

// SocketProtector lets Android VpnService exclude outbound core sockets from the TUN
// interface so traffic never loops back into the VPN tunnel.
type SocketProtector interface {
	Protect(fd int) bool
}

var (
	mu       sync.Mutex
	ctrl     *engine.Controller
	srv      *ipc.Server
	callback StateCallback
	bgCancel context.CancelFunc
)

// ConfigureMobileMemory enforces Go's soft memory limit, a balanced GC target,
// and bounded parallelism so iOS extensions stay under Jetsam without GC thrashing
// or saturating all CPU cores.
func ConfigureMobileMemory(limitMB int64) {
	if limitMB <= 0 {
		limitMB = DefaultIOSMemoryLimitMB
	}
	debug.SetMemoryLimit(limitMB * 1024 * 1024)
	// GOGC=25 with a 36 MiB soft limit made GC run almost continuously once
	// the live heap (mihomo + gVisor + rule sets) passed ~29 MiB: constant
	// collector CPU is heat. 50 keeps the same ceiling with half the cycles;
	// the memory limit still binds first under real pressure.
	debug.SetGCPercent(50)
	if runtime.GOOS == "ios" && runtime.GOMAXPROCS(0) > 2 {
		runtime.GOMAXPROCS(2)
	}
}

// SetSocketProtector installs or clears the host VPN socket protection hook.
func SetSocketProtector(p SocketProtector) {
	registerSocketProtector(p)
}

// UpdateSystemDNS pushes comma-separated underlying network DNS servers into mihomo's
// Android cmfa system resolver (falling back to reliable public resolvers if empty).
func UpdateSystemDNS(csvServers string) {
	var servers []string
	for _, raw := range strings.Split(csvServers, ",") {
		if s := strings.TrimSpace(raw); s != "" {
			servers = append(servers, s)
		}
	}
	if len(servers) == 0 {
		servers = []string{"223.5.5.5", "1.1.1.1", "8.8.8.8"}
	}
	applySystemDNS(servers)
}

// Init initializes the shared controller and live mihomo kernel inside the
// host-provided container directory (Android filesDir or iOS App Group container).
// Safe to call repeatedly: returns nil if already initialized.
func Init(dataDir string, memoryLimitMB int64) error {
	mu.Lock()
	defer mu.Unlock()
	if ctrl != nil && srv != nil {
		return nil
	}
	if memoryLimitMB > 0 {
		ConfigureMobileMemory(memoryLimitMB)
	}

	logStore := diaglog.NewStore(diaglog.DefaultMobileCapacity, diaglog.LevelWarn)
	log.SetOutput(io.MultiWriter(os.Stderr, logStore.StdLogWriter("core")))

	// Use dataDir as mihomo home so isolated tailnets/<id> state-dirs satisfy mihomo's subpath check.
	kernel, err := engine.NewMihomoKernel(dataDir)
	if err != nil {
		return err
	}
	if mk, ok := any(kernel).(interface{ SetMobileMode(bool) }); ok {
		mk.SetMobileMode(true)
	}
	c, err := engine.NewController(engine.Options{
		DataDir:    dataDir,
		Kernel:     kernel,
		MobileMode: true,
		LogStore:   logStore,
	})
	if err != nil {
		return err
	}
	c.Subscribe(func(snap v1.StateSnapshot) {
		mu.Lock()
		cb := callback
		mu.Unlock()
		if cb == nil {
			return
		}
		if raw, err := json.Marshal(snap); err == nil {
			cb.OnState(string(raw))
		}
	})
	bgCtx, cancel := context.WithCancel(context.Background())
	bgCancel = cancel
	ctrl = c
	srv = ipc.NewServer(c)
	c.StartBackground(bgCtx)
	return nil
}

// SetCallback registers the host listener for pushed StateSnapshot JSON strings
// and immediately emits the current snapshot asynchronously if initialized.
func SetCallback(cb StateCallback) {
	mu.Lock()
	callback = cb
	c := ctrl
	mu.Unlock()
	if cb != nil && c != nil {
		go func() {
			if raw, err := json.Marshal(c.Snapshot()); err == nil {
				cb.OnState(string(raw))
			}
		}()
	}
}

// Start connects the proxy over the host-established TUN file descriptor.
func Start(tunFd int64) error {
	mu.Lock()
	c := ctrl
	mu.Unlock()
	if c == nil {
		return ErrNotInitialized()
	}
	c.SetTunFD(int(tunFd))
	if _, err := c.Connect(); err != nil {
		c.SetTunFD(0)
		return err
	}
	return nil
}

// Stop disconnects the proxy cleanly and clears the active TUN FD.
func Stop() {
	mu.Lock()
	c := ctrl
	mu.Unlock()
	if c != nil {
		c.Disconnect()
	}
	// Host-app handoff: return Go heap pages to the OS so phys_footprint
	// drops after shutdown instead of staying at the offline peak.
	debug.FreeOSMemory()
}

// ReconcileNetwork refreshes DNS caches after underlying network transitions
// without tearing down the live VPN TUN interface or dropping active streams.
func ReconcileNetwork() {
	mu.Lock()
	c := ctrl
	mu.Unlock()
	if c != nil {
		_, _ = c.ReconcileNetwork(context.Background())
	}
}

// PrefetchAssets pre-downloads missing referenced rule-provider files into dataDir
// on the host process so a subsequent mobile VPN tunnel start avoids cold-start
// network blocking and peak parse memory inside restricted extension limits.
func PrefetchAssets(timeoutSecs int64) error {
	mu.Lock()
	c := ctrl
	mu.Unlock()
	if c == nil {
		return ErrNotInitialized()
	}
	if timeoutSecs <= 0 {
		timeoutSecs = 8
	} else if timeoutSecs > 30 {
		timeoutSecs = 30
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSecs)*time.Second)
	defer cancel()
	return c.PrefetchRuleProviders(ctx)
}

// Shutdown cancels background loops, disconnects cleanly, and resets the
// mobile singleton so a subsequent Init reloads fresh state from disk
// (required for iOS Host App <-> NEPacketTunnelProvider handoff).
func Shutdown() {
	mu.Lock()
	cancel := bgCancel
	bgCancel = nil
	c := ctrl
	ctrl = nil
	srv = nil
	callback = nil
	mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if c != nil {
		c.Disconnect()
		c.Close()
	}
	// Host-app handoff: collect the discarded offline controller/YAML state
	// and return Go heap pages to the OS so phys_footprint drops immediately.
	runtime.GC()
	debug.FreeOSMemory()
}

// Call executes a JSON-RPC v1 request string and returns the JSON response string.
func Call(requestJSON string) string {
	mu.Lock()
	s := srv
	mu.Unlock()
	if s == nil {
		raw, _ := json.Marshal(v1.Response{
			Version: v1.Version,
			Error:   &v1.RPCError{Code: "not_initialized", Message: "call mobile.Init first"},
		})
		return string(raw)
	}
	resp := s.Dispatch(context.Background(), []byte(requestJSON))
	raw, _ := json.Marshal(resp)
	return string(raw)
}

// RuntimeStatsJSON returns Go runtime counters as JSON for host-side
// diagnostics sampling (heap, GC count/pause, goroutines). The iOS tunnel
// extension samples this next to phys_footprint so a jetsam/heat report can
// distinguish GC thrashing (numGC climbing fast) from a plain memory peak.
func RuntimeStatsJSON() string {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	up, down, conns := engine.TrafficStats()
	raw, err := json.Marshal(map[string]int64{
		"heapAllocBytes": int64(ms.HeapAlloc),
		"heapSysBytes":   int64(ms.HeapSys),
		"heapIdleBytes":  int64(ms.HeapIdle),
		"stackInUse":     int64(ms.StackInuse),
		"numGC":          int64(ms.NumGC),
		"pauseTotalNs":   int64(ms.PauseTotalNs),
		"goroutines":     int64(runtime.NumGoroutine()),
		"gomaxprocs":     int64(runtime.GOMAXPROCS(0)),
		"uploadBytes":    up,
		"downloadBytes":  down,
		"connections":    conns,
	})
	if err != nil {
		return "{}"
	}
	return string(raw)
}

type notInitError struct{}

func (notInitError) Error() string { return "mobile core not initialized" }

func ErrNotInitialized() error { return notInitError{} }
