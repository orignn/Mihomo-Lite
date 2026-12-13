//go:build windows

package main

import (
	"context"
	_ "embed"
	"fmt"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	trayHostClass     = "MihomoLiteTrayHost"
	trayNotifyMessage = 0x8001 // WM_APP + 1; private to the tray owner.
	trayNativeUpdate  = 0x8002
	trayNotifyID      = 100
	traySelect        = 0x0400 // NIN_SELECT
	trayKeySelect     = 0x0401 // NIN_KEYSELECT
	trayContextMenu   = 0x007b // WM_CONTEXTMENU
	trayLeftButtonUp  = 0x0202
	trayRightButtonUp = 0x0205
	trayCommandQueue  = 32
)

//go:embed assets/tray-gray.ico
var trayIconGray []byte

//go:embed assets/tray-green.ico
var trayIconGreen []byte

var (
	trayDefWindowProc = user32.NewProc("DefWindowProcW")
	trayPostQuit      = user32.NewProc("PostQuitMessage")
	trayOwnerCallback uintptr
	// Win32 invokes this process's sole tray owner only on its locked OS thread.
	trayOwner *nativeTray
)

func init() { trayOwnerCallback = windows.NewCallback(trayOwnerWndProc) }

type nativeTray struct {
	app         *Application
	launcherURL string
	exit        func()
	commands    chan uint32
	state       atomic.Pointer[State]

	// Everything below here is owned by the Win32 message thread.
	hwnd, module, taskbarCreated                uintptr
	registered, closing                         bool
	notification, version4                      bool
	iconLast                                    uintptr
	tipLast                                     string
	iconGray, iconGreen                         uintptr
	menuTheme                                   trayMenuTheme
	menuIcons                                   trayMenuBitmapCache
	inMenu, menuStyleDirty, menuStyleRefreshing bool
	mouseClick                                  trayMouseSelection
}

func runTray(parent context.Context, app *Application, launcherURL string, exit func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restoreDPI := trayDPIContext()
	defer restoreDPI()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if ctx.Err() != nil {
		return
	}
	app.logger.Info("正在启动系统托盘")
	t := &nativeTray{app: app, launcherURL: launcherURL, exit: exit, commands: make(chan uint32, trayCommandQueue), menuTheme: initTrayMenuTheme()}
	defer t.close()
	updates, _, unsubscribe := app.events.subscribeStateUpdates()
	defer unsubscribe()
	st := app.State()
	t.state.Store(&st)
	if err := t.open(); err != nil {
		app.logger.Warn("系统托盘不可用", "error", err)
		return // The launcher and management server continue without a tray.
	}
	t.recoverIcon()
	closePopup := startTrayPopup(app, t.hwnd)
	defer closePopup()
	workerDone, closePosted := make(chan struct{}), make(chan struct{})
	go func(hwnd uintptr) {
		defer close(workerDone)
		t.runCommands(ctx, hwnd, updates)
	}(t.hwnd)
	go func(hwnd uintptr) {
		defer close(closePosted)
		<-ctx.Done()
		trayPost(hwnd, 0x0010, 0) // WM_CLOSE
	}(t.hwnd)
	defer func() {
		cancel()
		<-closePosted
		<-workerDone
	}()
	if err := trayMessageLoop(); err != nil {
		app.logger.Warn("系统托盘消息循环结束", "error", err)
	}
}

func (t *nativeTray) open() error {
	class := windows.StringToUTF16Ptr(trayHostClass)
	t.module, _, _ = kernel32.NewProc("GetModuleHandleW").Call(0)
	wc := trayWindowClass{size: uint32(unsafe.Sizeof(trayWindowClass{})), wndProc: trayOwnerCallback, instance: t.module, className: class}
	atom, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		return fmt.Errorf("注册托盘宿主窗口: %w", err)
	}
	t.registered = true
	trayOwner = t
	// A hidden top-level window, not HWND_MESSAGE (Explorer broadcasts
	// TaskbarCreated and system theme notifications to top-level windows).
	t.hwnd, _, err = user32.NewProc("CreateWindowExW").Call(0x80, uintptr(unsafe.Pointer(class)), 0,
		0x80000000, 0, 0, 1, 1, 0, 0, t.module, 0) // WS_EX_TOOLWINDOW, WS_POPUP
	if t.hwnd == 0 {
		return fmt.Errorf("创建托盘宿主窗口: %w", err)
	}
	name := windows.StringToUTF16Ptr("TaskbarCreated")
	t.taskbarCreated, _, _ = user32.NewProc("RegisterWindowMessageW").Call(uintptr(unsafe.Pointer(name)))
	if f := user32.NewProc("ChangeWindowMessageFilterEx"); t.taskbarCreated != 0 && f.Find() == nil {
		// Permit only this harmless recovery broadcast across integrity levels.
		f.Call(t.hwnd, t.taskbarCreated, 1, 0) // MSGFLT_ALLOW
	}
	t.iconGray = trayLoadIcon(trayIconGray)
	t.iconGreen = trayLoadIcon(trayIconGreen)
	return nil
}

func (t *nativeTray) close() {
	if t.notification {
		trayShellNotify(2, &trayNotifyData{hwnd: t.hwnd, uid: trayNotifyID}) // NIM_DELETE
	}
	if t.hwnd != 0 {
		user32.NewProc("DestroyWindow").Call(t.hwnd)
	}
	if t.registered {
		class := windows.StringToUTF16Ptr(trayHostClass)
		user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(class)), t.module)
	}
	if trayOwner == t {
		trayOwner = nil
	}
	for _, icon := range []uintptr{t.iconGray, t.iconGreen} {
		if icon != 0 { // The LoadIconW shared fallback is not in this list.
			user32.NewProc("DestroyIcon").Call(icon)
		}
	}
	t.menuIcons.reset()
	t.menuTheme.close()
}

func trayOwnerWndProc(hwnd, message, wp, lp uintptr) uintptr {
	if t := trayOwner; t != nil && t.hwnd == hwnd {
		switch message {
		case trayNotifyMessage:
			if !t.closing && !t.inMenu && t.notification {
				t.notify(wp, lp)
			}
			return 0
		case trayNativeUpdate:
			if !t.closing {
				t.updateIcon()
			}
			return 0
		case 0x0111: // WM_COMMAND: accepts the same fixed local commands, no payload.
			if lp == 0 && wp == uintptr(uint16(wp)) {
				t.queueCommand(uint32(wp))
			}
			return 0
		case 0x001f: // WM_CANCELMODE
			if t.inMenu {
				trayEndMenu.Call()
			}
		case 0x001a, 0x0015, 0x031a: // WM_SETTINGCHANGE, WM_SYSCOLORCHANGE, WM_THEMECHANGED
			t.refreshMenuStyle() // Includes ImmersiveColorSet; no lParam dereference.
		case 0x0010: // WM_CLOSE
			t.beginClose()
			return 0
		case 0x0011: // WM_QUERYENDSESSION
			return 1
		case 0x0016: // WM_ENDSESSION
			if wp != 0 {
				t.beginClose()
			}
			return 0
		default:
			if message != 0 && message == t.taskbarCreated && !t.closing {
				t.recoverIcon()
				return 0
			}
		}
	}
	r, _, _ := trayDefWindowProc.Call(hwnd, message, wp, lp)
	return r
}

func (t *nativeTray) beginClose() {
	if t.closing {
		return
	}
	t.closing = true
	t.exit() // main() owns the actual shutdown, core stop and proxy restoration.
	if t.inMenu {
		trayEndMenu.Call() // Post WM_QUIT only after TrackPopupMenuEx returns.
	} else {
		trayPostQuit.Call(0)
	}
}

// Decode the low-word event/high-word icon ID and signed screen coordinates
// only when the Shell accepted version 4. Legacy mode uses the old mouse pair.
func decodeTrayNotification(version4 bool, wp, lp uintptr) (event uint16, at trayPoint, positioned bool) {
	if version4 {
		if uint16(lp>>16) != trayNotifyID {
			return 0, trayPoint{}, false
		}
		event, at = uint16(lp), trayPoint{int32(int16(wp)), int32(int16(wp >> 16))}
		switch event {
		case traySelect, trayKeySelect, trayContextMenu, trayLeftButtonUp:
			return event, at, at != (trayPoint{-1, -1})
		}
	} else if wp == trayNotifyID {
		switch lp {
		case trayLeftButtonUp:
			return trayLeftButtonUp, trayPoint{}, false
		case trayRightButtonUp:
			return trayContextMenu, trayPoint{}, false
		}
	}
	return 0, trayPoint{}, false
}

type trayMouseSelection struct {
	event uint16
	at    time.Time
}

func (l *trayMouseSelection) accept(event uint16, at time.Time) bool {
	if event != traySelect && event != trayLeftButtonUp {
		*l = trayMouseSelection{}
		return true
	}
	// Some Shell versions send both WM_LBUTTONUP and NIN_SELECT for the same
	// release. An ordinary repeated click sends its primary event again.
	if l.event != 0 && l.event != event && at.Sub(l.at) < 150*time.Millisecond {
		return false
	}
	*l = trayMouseSelection{event, at}
	return true
}

func (t *nativeTray) notify(wp, lp uintptr) {
	event, pt, hasPoint := decodeTrayNotification(t.version4, wp, lp)
	if event == 0 || !t.mouseClick.accept(event, time.Now()) {
		return
	}
	if !hasPoint {
		pt = trayCursor()
		if icon, ok := trayIconRect(t.hwnd); ok {
			pt = icon.center()
		}
	}
	if event == trayContextMenu {
		t.showMenu(pt)
		return
	}
	anchor := pt
	if icon, ok := trayIconRect(t.hwnd); ok {
		anchor = icon.center()
	}
	if !trayToggleCard(anchor) {
		t.showMenu(pt) // Also works before WebView2 is ready or without the runtime.
	}
}

func (t *nativeTray) queueCommand(cmd uint32) {
	if t.closing {
		return
	}
	switch cmd {
	case trayCommandQuit:
		t.beginClose()
		return
	case trayCommandLauncher, trayCommandPanel, trayCommandConnect, trayCommandDisconnect, trayCommandRestart:
	default:
		return
	}
	select {
	case t.commands <- cmd:
	default:
		t.app.logger.Warn("托盘命令队列已满，请稍后重试")
	}
}

func (t *nativeTray) runCommands(ctx context.Context, hwnd uintptr, updates <-chan State) {
	ticker := time.NewTicker(800 * time.Millisecond)
	defer ticker.Stop()
	publish := func(st State) {
		t.state.Store(&st)
		trayPost(hwnd, trayNativeUpdate, 0)
	}
	registryFailed := false
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-updates:
			// Sample current state, not an older queued SSE snapshot. All
			// filesystem and application lock work stays off the Win32 UI thread.
			publish(t.app.State())
		case <-ticker.C:
			// Keep settings on the left card synchronized with external changes;
			// the right menu itself has no registry-writing switches.
			if err := t.app.syncAutoStartFromRegistry(); err != nil {
				if !registryFailed {
					t.app.logger.Warn("读取开机自启状态失败", "error", err)
				}
				registryFailed = true
			} else {
				registryFailed = false
			}
			publish(t.app.State())
		case cmd := <-t.commands:
			if ctx.Err() == nil {
				t.dispatch(cmd)
				publish(t.app.State())
			}
		}
	}
}

func (t *nativeTray) dispatch(cmd uint32) {
	st := t.app.State()
	if !trayMenuCommandAllowed(cmd, st) {
		return // Never reinterpret a stale connect row as disconnect, or vice versa.
	}
	var err error
	switch cmd {
	case trayCommandLauncher:
		openURL(t.launcherURL)
	case trayCommandPanel:
		openURL(st.PanelURL)
	case trayCommandConnect:
		err = t.app.requestConnect()
	case trayCommandDisconnect:
		err = t.app.requestDisconnect()
	case trayCommandRestart:
		err = t.app.requestReconnect()
	}
	if err != nil {
		t.app.logger.Error("托盘连接操作未完成", "command", cmd, "error", err)
	}
}
