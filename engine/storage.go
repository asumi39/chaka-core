package engine

import (
	"fmt"
	"os"
	"path/filepath"
)

// persistedRuntimeState records user preferences and crash-recovery markers.
type persistedRuntimeState struct {
	Mode             string   `json:"mode,omitempty"`
	TunnelMode       string   `json:"tunnelMode,omitempty"`
	SelectedNode     string   `json:"selectedNode,omitempty"`
	WasConnected     bool     `json:"wasConnected,omitempty"`
	SysProxyServices []string `json:"sysProxyServices,omitempty"`
}

// writeFileAtomic writes data to a temp file in the target directory, fsyncs, and
// atomically renames it into place so crashes never leave truncated JSON/YAML files.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("atomic write mkdir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".chaka-tmp-*")
	if err != nil {
		return fmt.Errorf("atomic write create temp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomic write write: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomic write chmod: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("atomic write sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("atomic write close: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("atomic write rename: %w", err)
	}
	cleanup = false
	return nil
}
