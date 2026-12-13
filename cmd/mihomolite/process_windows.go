//go:build windows

package main

import (
	"errors"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func replaceFile(source, target string) error {
	src, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	flags := uint32(windows.MOVEFILE_REPLACE_EXISTING | windows.MOVEFILE_WRITE_THROUGH)
	var lastErr error
	for i, delay := range []time.Duration{0, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond} {
		if i > 0 {
			time.Sleep(delay)
		}
		lastErr = windows.MoveFileEx(src, dst, flags)
		if lastErr == nil {
			return nil
		}
		if !errors.Is(lastErr, windows.ERROR_ACCESS_DENIED) && !errors.Is(lastErr, windows.ERROR_SHARING_VIOLATION) {
			return lastErr
		}
	}
	return lastErr
}

func hiddenProcessAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

func processExists(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == uint32(259)
}
func terminateProcess(pid int) {
	if pid <= 0 {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_ = windows.TerminateProcess(h, 0)
}
func killProcess(pid int) { terminateProcess(pid) }
