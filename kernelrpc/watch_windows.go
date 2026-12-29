//go:build windows

package kernelrpc

import (
	"context"
	"errors"
	"log"

	"golang.org/x/sys/windows"
)

// WatchProcessExit blocks until process pid exits or ctx is canceled.
// If pid exits while ctx is still active, onExit is invoked once.
func WatchProcessExit(ctx context.Context, pid int, onExit func()) {
	if pid <= 0 || onExit == nil {
		return
	}
	procHandle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			if ctx.Err() == nil {
				onExit()
			}
			return
		}
		log.Printf("kernelrpc: OpenProcess(%d) failed, owner watchdog disabled: %v", pid, err)
		return
	}
	defer windows.CloseHandle(procHandle)

	cancelEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		log.Printf("kernelrpc: CreateEvent failed, owner watchdog disabled: %v", err)
		return
	}
	defer windows.CloseHandle(cancelEvent)

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = windows.SetEvent(cancelEvent)
		case <-done:
		}
	}()

	handles := []windows.Handle{procHandle, cancelEvent}
	res, err := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
	if err != nil {
		log.Printf("kernelrpc: WaitForMultipleObjects(%d) failed: %v", pid, err)
		return
	}
	if res == windows.WAIT_OBJECT_0 && ctx.Err() == nil {
		onExit()
	}
}
