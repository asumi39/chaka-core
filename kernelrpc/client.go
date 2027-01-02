package kernelrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Client speaks kernelrpc over a Unix domain socket to the privileged helper.
type Client struct {
	socketPath    string
	mihomoVersion string
	dialTimeout   time.Duration
	callTimeout   time.Duration
	seq           atomic.Uint64

	mu      sync.RWMutex
	dataDir string
}

// NewClient creates a kernelrpc Client targeting socketPath.
func NewClient(socketPath, mihomoVersion string) *Client {
	return &Client{
		socketPath:    socketPath,
		mihomoVersion: mihomoVersion,
		dialTimeout:   time.Second,
		callTimeout:   10 * time.Second,
	}
}

// SetDataDir configures the user data directory sent on validate/start/reload calls.
func (c *Client) SetDataDir(dir string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.dataDir = dir
	c.mu.Unlock()
}

func (c *Client) getDataDir() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.dataDir
}

// SocketPath returns the configured Unix socket path.
func (c *Client) SocketPath() string {
	return c.socketPath
}

func (c *Client) Mode() string {
	return "mihomo/" + c.mihomoVersion + " (helper)"
}

func (c *Client) Privileged() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	info, err := c.HelperInfo(ctx)
	return err == nil && info.Privileged
}

// HelperInfo queries kernel.version from the privileged helper.
func (c *Client) HelperInfo(ctx context.Context) (Info, error) {
	var info Info
	if err := c.call(ctx, "kernel.version", nil, &info, 1500*time.Millisecond); err != nil {
		return Info{}, err
	}
	return info, nil
}

func (c *Client) Validate(cfgYAML []byte) error {
	var out OKResult
	return c.call(context.Background(), "kernel.validate", ConfigParams{YAML: cfgYAML, DataDir: c.getDataDir()}, &out, 30*time.Second)
}

func (c *Client) Start(cfgYAML []byte) error {
	var out OKResult
	return c.call(context.Background(), "kernel.start", ConfigParams{YAML: cfgYAML, OwnerPID: os.Getpid(), DataDir: c.getDataDir()}, &out, 30*time.Second)
}

func (c *Client) Reload(cfgYAML []byte) error {
	var out OKResult
	return c.call(context.Background(), "kernel.reload", ConfigParams{YAML: cfgYAML, OwnerPID: os.Getpid(), DataDir: c.getDataDir()}, &out, 30*time.Second)
}

func (c *Client) Stop() error {
	var out OKResult
	return c.call(context.Background(), "kernel.stop", nil, &out, c.callTimeout)
}

func (c *Client) SetModeFast(mode string) error {
	var out OKResult
	return c.call(context.Background(), "kernel.setModeFast", ModeParams{Mode: mode}, &out, c.callTimeout)
}

func (c *Client) SelectProxy(group, name string) error {
	var out OKResult
	return c.call(context.Background(), "kernel.selectProxy", SelectProxyParams{Group: group, Name: name}, &out, c.callTimeout)
}

func (c *Client) CloseAllConnections() int {
	var out CloseResult
	if err := c.call(context.Background(), "kernel.closeAllConnections", nil, &out, c.callTimeout); err != nil {
		return 0
	}
	return out.Closed
}

func (c *Client) FlushDNS() {
	var out OKResult
	_ = c.call(context.Background(), "kernel.flushDNS", nil, &out, c.callTimeout)
}

func (c *Client) Delay(name, url string) (int, error) {
	var out DelayResult
	if err := c.call(context.Background(), "kernel.delay", DelayParams{Name: name, URL: url}, &out, 8*time.Second); err != nil {
		return 0, err
	}
	return out.Delay, nil
}

// Logs pulls buffered log entries from the privileged helper since afterSeq.
func (c *Client) Logs(ctx context.Context, afterSeq uint64, limit int) (LogsResult, error) {
	var out LogsResult
	if err := c.call(ctx, "kernel.logs", LogsParams{AfterSeq: afterSeq, Limit: limit}, &out, 800*time.Millisecond); err != nil {
		return LogsResult{}, err
	}
	return out, nil
}

// SetLogLevel updates the privileged helper's minimum captured log level.
func (c *Client) SetLogLevel(ctx context.Context, level string) error {
	var out OKResult
	return c.call(ctx, "kernel.setLogLevel", LogLevelParams{Level: level}, &out, 800*time.Millisecond)
}

func (c *Client) call(ctx context.Context, method string, params any, result any, timeout time.Duration) error {
	if c == nil || c.socketPath == "" {
		return fmt.Errorf("kernelrpc: helper socket not configured")
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	conn, err := dialSocket(ctx, c.socketPath, c.dialTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	var rawParams json.RawMessage
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("kernelrpc: encode params: %w", err)
		}
		rawParams = encoded
	}

	req := Request{
		ID:      fmt.Sprintf("k-%d", c.seq.Add(1)),
		Version: ProtocolVersion,
		Method:  method,
		Params:  rawParams,
	}
	line, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("kernelrpc: encode request: %w", err)
	}
	line = append(line, '\n')
	if _, err := conn.Write(line); err != nil {
		return err
	}

	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return err
		}
		return fmt.Errorf("kernelrpc: connection closed without response")
	}

	var resp Response
	if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
		return fmt.Errorf("kernelrpc: decode response: %w", err)
	}
	if resp.Error != nil {
		return resp.Error
	}
	if result != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, result); err != nil {
			return fmt.Errorf("kernelrpc: decode result: %w", err)
		}
	}
	return nil
}
