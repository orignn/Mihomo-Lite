//go:build windows

package main

import (
	"errors"
	"unsafe"
)

const trayPopupHide = 0x8001 // WM_APP + 1, only acted on by the card HWND.

func trayPost(hwnd, message, wparam uintptr) bool {
	ok, _, _ := user32.NewProc("PostMessageW").Call(hwnd, message, wparam, 0)
	return ok != 0
}

func (a *Application) runTrayCardAction(action, launcherURL string, exit func()) error {
	hwnd := a.trayCard.window.Load()
	if hwnd == 0 || (a.lifecycleContext != nil && a.lifecycleContext.Err() != nil) {
		return errors.New("托盘卡片未就绪")
	}
	switch action {
	case "open-launcher":
		openURL(launcherURL)
	case "open-panel":
		state := a.State()
		if !trayPanelReady(state) {
			return errors.New("Zashboard 面板尚未就绪")
		}
		openURL(state.PanelURL)
	case "hide":
		// Escape hides the card without affecting the background connection.
	case "quit":
		trayPost(hwnd, trayPopupHide, 0)
		exit() // Same cleanup path as the native menu's quit item.
		return nil
	default:
		return errors.New("不支持的托盘操作")
	}
	trayPost(hwnd, trayPopupHide, 0)
	return nil
}

func trayDPIContext() func() {
	set := user32.NewProc("SetThreadDpiAwarenessContext")
	if set.Find() == nil {
		if old, _, _ := set.Call(^uintptr(3)); old != 0 { // PER_MONITOR_AWARE_V2 (-4)
			return func() { set.Call(old) }
		}
	}
	return func() {}
}

type trayWindowClass struct {
	size, style                        uint32
	wndProc                            uintptr
	classExtra, windowExtra            int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSmall                          uintptr
}

func trayWindowDPI(hwnd uintptr) uint32 {
	if get := user32.NewProc("GetDpiForWindow"); get.Find() == nil {
		if value, _, _ := get.Call(hwnd); value != 0 {
			return uint32(value)
		}
	}
	return 96
}

func trayMessageLoop() error {
	var msg struct {
		hwnd           uintptr
		message        uint32
		wparam, lparam uintptr
		time           uint32
		x, y           int32
		private        uint32
	}
	get, translate, dispatch := user32.NewProc("GetMessageW"), user32.NewProc("TranslateMessage"), user32.NewProc("DispatchMessageW")
	for {
		r, _, err := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		switch int32(r) {
		case -1:
			return err
		case 0:
			return nil
		default:
			translate.Call(uintptr(unsafe.Pointer(&msg)))
			dispatch.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}
