// Package mobile provides the gomobile-compatible FFI surface for Android (.aar)
// and future iOS (.xcframework) NEPacketTunnelProvider extensions.
package mobile

import (
	"context"
	"encoding/json"
	"runtime/debug"
	"sync"

	"github.com/asumi39/chaka-core/engine"
	"github.com/asumi39/chaka-core/ipc"
	v1 "github.com/asumi39/chaka-core/protocol/v1"
)

const (
	// DefaultIOSMemoryLimitMB keeps Go heap headroom below Apple's 50 MB Jetsam ceiling.
	DefaultIOSMemoryLimitMB int64 = 28
)

// StateCallback receives serialized StateSnapshot JSON updates on mobile hosts.
type StateCallback interface {
	OnState(snapshotJSON string)
}

var (
	mu       sync.Mutex
	ctrl     *engine.Controller
	srv      *ipc.Server
	callback StateCallback
)

// ConfigureMobileMemory enforces Go's soft memory limit and aggressive GC.
// Call this immediately when starting an iOS NEPacketTunnelProvider extension.
func ConfigureMobileMemory(limitMB int64) {
	if limitMB <= 0 {
		limitMB = DefaultIOSMemoryLimitMB
	}
	debug.SetMemoryLimit(limitMB * 1024 * 1024)
	debug.SetGCPercent(10)
}

// Init initializes the shared controller and live mihomo kernel inside the
// host-provided container directory (Android filesDir or iOS App Group container).
func Init(dataDir string, memoryLimitMB int64) error {
	if memoryLimitMB > 0 {
		ConfigureMobileMemory(memoryLimitMB)
	}
	mu.Lock()
	defer mu.Unlock()

	// Use dataDir as mihomo home so isolated tailnets/<id> state-dirs satisfy mihomo's subpath check.
	kernel, err := engine.NewMihomoKernel(dataDir)
	if err != nil {
		return err
	}
	c, err := engine.NewController(engine.Options{
		DataDir: dataDir,
		Kernel:  kernel,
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
	ctrl = c
	srv = ipc.NewServer(c)
	return nil
}

// SetCallback registers the host listener for pushed StateSnapshot JSON strings.
func SetCallback(cb StateCallback) {
	mu.Lock()
	defer mu.Unlock()
	callback = cb
}

// Start connects the proxy (tunFd is reserved for live mihomo/tun2socks handoff).
func Start(tunFd int64) error {
	_ = tunFd
	mu.Lock()
	c := ctrl
	mu.Unlock()
	if c == nil {
		return ErrNotInitialized()
	}
	_, err := c.Connect()
	return err
}

// Stop disconnects the proxy cleanly.
func Stop() {
	mu.Lock()
	c := ctrl
	mu.Unlock()
	if c != nil {
		c.Disconnect()
	}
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

type notInitError struct{}

func (notInitError) Error() string { return "mobile core not initialized" }

func ErrNotInitialized() error { return notInitError{} }
