// Package kernelrpc defines the frozen, minimal Unix-socket RPC protocol
// between the user-space Chaka control plane and the privileged TUN kernel helper.
package kernelrpc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
)

const (
	// ProtocolVersion identifies the frozen kernel helper RPC contract.
	ProtocolVersion = "1.0"
	// HelperVersion identifies the privileged helper implementation revision.
	// Bump it ONLY when kernelrpc or the mihomo kernel wrapper changes in a way that
	// requires reinstalling the root helper (it triggers an admin-approved upgrade).
	// Control-plane-only changes must NOT bump it.
	HelperVersion = "1.4"
)

// Kernel is the minimal runtime interface exposed by the privileged helper.
// It mirrors engine.Kernel without importing engine to prevent import cycles.
type Kernel interface {
	Mode() string
	Privileged() bool
	Validate(cfgYAML []byte) error
	Start(cfgYAML []byte) error
	Reload(cfgYAML []byte) error
	Stop() error
	SetModeFast(mode string) error
	SelectProxy(group, name string) error
	CloseAllConnections() int
	FlushDNS()
	Delay(name, url string) (int, error)
}

// Info is returned by kernel.version.
type Info struct {
	ProtocolVersion string `json:"protocolVersion"`
	HelperVersion   string `json:"helperVersion"`
	MihomoVersion   string `json:"mihomoVersion"`
	CoreVersion     string `json:"coreVersion"`
	BinarySHA256    string `json:"binarySha256,omitempty"`
	Privileged      bool   `json:"privileged"`
	Running         bool   `json:"running"`
	PID             int    `json:"pid"`
}

// Request is a newline-delimited JSON-RPC envelope sent to the kernel helper.
type Request struct {
	ID      string          `json:"id"`
	Version string          `json:"version"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a newline-delimited JSON-RPC response from the kernel helper.
type Response struct {
	ID      string          `json:"id"`
	Version string          `json:"version"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError carries structured failure codes across kernelrpc.
type RPCError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

type ConfigParams struct {
	YAML     []byte `json:"yaml"`
	OwnerPID int    `json:"ownerPid,omitempty"`
	DataDir  string `json:"dataDir,omitempty"`
}

type ModeParams struct {
	Mode string `json:"mode"`
}

type SelectProxyParams struct {
	Group string `json:"group"`
	Name  string `json:"name"`
}

type DelayParams struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type CloseResult struct {
	Closed int `json:"closed"`
}

type DelayResult struct {
	Delay int `json:"delay"`
}

type OKResult struct {
	OK bool `json:"ok"`
}

// LogEntry mirrors protocol/v1.LogEntry for helper-process diagnostic streaming.
type LogEntry struct {
	Seq     uint64 `json:"seq"`
	Time    string `json:"time"`
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

type LogsParams struct {
	AfterSeq uint64 `json:"afterSeq,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

type LogsResult struct {
	Entries  []LogEntry `json:"entries"`
	NextSeq  uint64     `json:"nextSeq"`
	LogLevel string     `json:"logLevel"`
}

type LogLevelParams struct {
	Level string `json:"level"`
}

var (
	execHashOnce sync.Once
	execHashVal  string
)

// ExecutableSHA256 returns the lowercase hex SHA-256 digest of the running
// executable binary, cached after the first call.
func ExecutableSHA256() string {
	execHashOnce.Do(func() {
		execPath, err := os.Executable()
		if err != nil {
			return
		}
		if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
			execPath = resolved
		}
		f, err := os.Open(execPath)
		if err != nil {
			return
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return
		}
		execHashVal = hex.EncodeToString(h.Sum(nil))
	})
	return execHashVal
}
