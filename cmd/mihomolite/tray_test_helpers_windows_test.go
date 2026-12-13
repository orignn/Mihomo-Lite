//go:build windows

package main

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func trayTestEventually(t *testing.T, timeout time.Duration, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func trayTestWindowFor(pid int) uintptr {
	class := windows.StringToUTF16Ptr(trayHostClass)
	var hwnd uintptr
	for {
		hwnd, _, _ = user32.NewProc("FindWindowExW").Call(0, hwnd, uintptr(unsafe.Pointer(class)), 0)
		if hwnd == 0 {
			return 0
		}
		var owner uint32
		user32.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&owner)))
		if owner == uint32(pid) {
			return hwnd
		}
	}
}
