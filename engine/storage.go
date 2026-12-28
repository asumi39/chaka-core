package engine

import (
	"fmt"
	"io/fs"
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

func chownIfRoot(path string, ownerUID int) {
	if ownerUID <= 0 || os.Geteuid() != 0 {
		return
	}
	_ = os.Chown(path, ownerUID, -1)
}

func chownTreeIfRoot(root string, ownerUID int) {
	if root == "" || ownerUID <= 0 || os.Geteuid() != 0 {
		return
	}
	_ = filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		_ = os.Chown(p, ownerUID, -1)
		return nil
	})
}

// writeFileAtomic writes data to a temp file in the target directory, fsyncs, and
// atomically renames it into place so crashes never leave truncated JSON/YAML files.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	return writeFileAtomicOwned(path, data, perm, -1)
}

// writeFileAtomicOwned is like writeFileAtomic and additionally assigns ownerUID
// when running as root (for privileged LaunchDaemon mode sharing user dataDir).
func writeFileAtomicOwned(path string, data []byte, perm os.FileMode, ownerUID int) error {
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
	chownIfRoot(tmpPath, ownerUID)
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
