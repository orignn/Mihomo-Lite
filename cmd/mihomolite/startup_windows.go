//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

func detachInheritedConsole() {
	// Release builds use the GUI subsystem. Also detach console-subsystem development builds.
	kernel32.NewProc("FreeConsole").Call()
}

func showStartupError(err error) {
	text := windows.StringToUTF16Ptr("启动失败: " + err.Error())
	title := windows.StringToUTF16Ptr("Mihomo Lite")
	user32.NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), 0x10)
}
