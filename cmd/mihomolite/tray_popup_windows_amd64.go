//go:build windows && amd64

package main

import (
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	trayCardClass      = "MihomoLiteTrayCard"
	trayPopupUpdate    = 0x8002
	trayPopupLayout    = 0x8003
	trayPopupInitTimer = 1
)

var (
	trayOle32     = windows.NewLazySystemDLL("ole32.dll")
	trayDwm       = windows.NewLazySystemDLL("dwmapi.dll")
	trayGDI       = windows.NewLazySystemDLL("gdi32.dll")
	trayPopupProc = windows.NewCallback(trayCardWndProc)
	// Accessed only by the native tray STA. One launcher owns one card.
	trayPopup *trayPopupWindow
)

type trayPopupWindow struct {
	app                *Application
	tray, hwnd, module uintptr
	view               *trayWebView
	registered, com    bool
	ready, visible     bool
	rounded, acrylic   bool
	positioning        bool
	anchor             trayPoint
	notification       error
	deactivatedOnIcon  time.Time
	layout             trayViewLayout
	backdropApplied    bool
}

func startTrayPopup(app *Application, tray uintptr) func() {
	if app.trayCard == nil {
		return func() {}
	}
	p := &trayPopupWindow{app: app, tray: tray}
	if err := p.initialize(); err != nil {
		p.close()
		app.logger.Warn("托盘卡片不可用，使用原生菜单", "error", err)
		return func() {}
	}
	return p.close
}

func (p *trayPopupWindow) initialize() error {
	hr, _, _ := trayOle32.NewProc("CoInitializeEx").Call(0, 2) // COINIT_APARTMENTTHREADED
	if int32(hr) < 0 {
		return fmt.Errorf("CoInitializeEx HRESULT 0x%08x", uint32(hr))
	}
	p.com = true
	entry, profile, err := prepareTrayWebView2(p.app.dataDir)
	if err != nil {
		return err
	}
	class := windows.StringToUTF16Ptr(trayCardClass)
	p.module, _, _ = kernel32.NewProc("GetModuleHandleW").Call(0)
	cursor, _, _ := user32.NewProc("LoadCursorW").Call(0, 32512) // IDC_ARROW
	wc := trayWindowClass{wndProc: trayPopupProc, instance: p.module, cursor: cursor, className: class}
	wc.size = uint32(unsafe.Sizeof(wc))
	atom, _, err := user32.NewProc("RegisterClassExW").Call(uintptr(unsafe.Pointer(&wc)))
	if atom == 0 {
		return fmt.Errorf("注册托盘卡片窗口: %w", err)
	}
	p.registered = true
	trayPopup = p
	title := windows.StringToUTF16Ptr("Mihomo Lite 迷你托盘卡片")
	// A hidden, non-taskbar top-level window. No WS_EX_NOACTIVATE: focus and
	// keyboard accessibility are intentional, and losing activation hides it.
	p.hwnd, _, err = user32.NewProc("CreateWindowExW").Call(0x88, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)),
		0x80000000, 0, 0, trayCardWidth, trayCardHeight, 0, 0, p.module, 0)
	if p.hwnd == 0 {
		return fmt.Errorf("创建托盘卡片窗口: %w", err)
	}
	// Scale initial hidden viewport to physical pixels for the window's DPI so
	// WebView2 measures the 300px card layout accurately on high-DPI displays.
	initDPI := trayWindowDPI(p.hwnd)
	user32.NewProc("SetWindowPos").Call(p.hwnd, 0, 0, 0,
		uintptr(trayPixels(trayCardWidth, initDPI)), uintptr(trayPixels(trayCardHeight, initDPI)),
		0x0002|0x0004|0x0010) // SWP_NOMOVE | SWP_NOZORDER | SWP_NOACTIVATE
	p.configureMaterial()
	p.view, err = newTrayWebView(entry, p.hwnd, profile, p.app.trayCard.pageURL(), p.acrylic,
		func(result error) {
			p.notification = result
			trayPost(p.hwnd, trayPopupUpdate, 0)
		}, func() { trayPost(p.hwnd, trayPopupHide, 0) }, func(layout trayViewLayout) {
			p.layout = layout
			trayPost(p.hwnd, trayPopupLayout, 0)
		})
	if err == nil {
		p.resize()
		user32.NewProc("SetTimer").Call(p.hwnd, trayPopupInitTimer, 20000, 0)
	}
	return err
}

func trayToggleCard(anchor trayPoint) bool {
	p := trayPopup
	return p != nil && p.ready && p.toggle(anchor)
}

func trayHideCardForMenu() {
	if p := trayPopup; p != nil {
		p.deactivatedOnIcon = time.Time{}
		p.hide()
	}
}

func trayCardWndProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	p := trayPopup
	if p != nil && hwnd == p.hwnd {
		switch msg {
		case trayPopupUpdate:
			if p.notification != nil {
				p.disable(p.notification)
			} else if p.view != nil && !p.ready {
				user32.NewProc("KillTimer").Call(hwnd, trayPopupInitTimer)
				p.ready = true
				p.app.trayCard.window.Store(hwnd)
				p.applyLayout()
				p.app.logger.Info("托盘卡片已就绪")
			}
			return 0
		case trayPopupLayout:
			if p.ready {
				p.applyLayout()
			}
			return 0
		case 0x0113: // WM_TIMER
			if wparam == trayPopupInitTimer && !p.ready {
				p.disable(fmt.Errorf("WebView2 初始化超时"))
				return 0
			}
		case trayPopupHide, 0x0010: // also WM_CLOSE never quits the launcher
			p.hide()
			return 0
		case 0x0100: // WM_KEYDOWN
			if wparam == 0x1b { // VK_ESCAPE (WebView has a corresponding handler)
				p.hide()
				return 0
			}
		case 0x0006: // WM_ACTIVATE, WA_INACTIVE
			if uint16(wparam) == 0 && p.visible {
				// With some taskbar builds the icon's click deactivates the card
				// before the left-button-up notification reaches our tray HWND.
				if rect, ok := trayIconRect(p.tray); ok && rect.contains(trayCursor()) {
					primaryVK := uintptr(1) // VK_LBUTTON
					if swapped, _, _ := user32.NewProc("GetSystemMetrics").Call(23); swapped != 0 { // SM_SWAPBUTTON
						primaryVK = 2 // VK_RBUTTON
					}
					if state, _, _ := user32.NewProc("GetAsyncKeyState").Call(primaryVK); int16(state) < 0 {
						p.deactivatedOnIcon = time.Now()
					}
				}
				p.hide()
			}
		case 0x0005: // WM_SIZE
			if !p.positioning {
				p.resize()
			}
		case 0x02e0, 0x007e: // WM_DPICHANGED / WM_DISPLAYCHANGE
			if p.visible {
				p.place(p.anchor)
			}
		case 0x0014: // WM_ERASEBKGND: WebView2 paints the client area.
			return 1
		case 0x001a, 0x031e: // WM_SETTINGCHANGE / WM_DWMCOMPOSITIONCHANGED
			p.applyDarkMode()
		}
	}
	r, _, _ := user32.NewProc("DefWindowProcW").Call(hwnd, msg, wparam, lparam)
	return r
}

func (p *trayPopupWindow) toggle(anchor trayPoint) bool {
	justHidden := time.Since(p.deactivatedOnIcon) < 500*time.Millisecond
	p.deactivatedOnIcon = time.Time{}
	if p.visible || justHidden {
		p.hide()
		return true
	}
	if !p.place(anchor) {
		return false
	}
	p.visible = true
	procShowWindow.Call(p.hwnd, 5) // SW_SHOW
	procSetForegroundWindow.Call(p.hwnd)
	if p.visible {
		p.view.setVisible(true)
		p.view.focus()
	}
	return true
}

func (p *trayPopupWindow) hide() {
	if !p.visible {
		return
	}
	p.visible = false
	procShowWindow.Call(p.hwnd, 0) // SW_HIDE
	if p.view != nil {
		p.view.script(`window.dispatchEvent(new Event("tray-hidden"))`)
		p.view.setVisible(false)
	}
}

func (p *trayPopupWindow) disable(err error) {
	if p.view != nil {
		user32.NewProc("KillTimer").Call(p.hwnd, trayPopupInitTimer)
		p.app.trayCard.window.Store(0)
		p.ready = false
		p.hide()
		p.view.close()
		p.view = nil
		p.app.logger.Warn("托盘卡片不可用，使用原生菜单", "error", err)
	}
}

func (p *trayPopupWindow) close() {
	p.app.trayCard.window.Store(0)
	p.ready = false
	p.hide()
	if p.view != nil {
		p.view.close()
		p.view = nil
	}
	if p.hwnd != 0 {
		user32.NewProc("DestroyWindow").Call(p.hwnd)
		p.hwnd = 0
	}
	if trayPopup == p {
		trayPopup = nil
	}
	if p.registered {
		class := windows.StringToUTF16Ptr(trayCardClass)
		user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(class)), p.module)
	}
	if p.com {
		trayOle32.NewProc("CoUninitialize").Call()
	}
}

func (p *trayPopupWindow) resize() {
	if p.view != nil {
		var client trayRect
		if ok, _, _ := user32.NewProc("GetClientRect").Call(p.hwnd, uintptr(unsafe.Pointer(&client))); ok != 0 {
			p.view.resize(client.width(), client.height())
		}
	}
}

type trayMonitorInfo struct {
	size          uint32
	monitor, work trayRect
	flags         uint32
}

func (p *trayPopupWindow) place(anchor trayPoint) bool {
	if p.positioning {
		return false
	}
	p.positioning = true
	defer func() { p.positioning = false }()
	// POINT is an 8-byte by-value argument on Windows x64.
	point := uintptr(uint32(anchor.X)) | uintptr(uint32(anchor.Y))<<32
	monitor, _, _ := user32.NewProc("MonitorFromPoint").Call(point, 2) // MONITOR_DEFAULTTONEAREST
	info := trayMonitorInfo{size: uint32(unsafe.Sizeof(trayMonitorInfo{}))}
	ok, _, _ := user32.NewProc("GetMonitorInfoW").Call(monitor, uintptr(unsafe.Pointer(&info)))
	if ok == 0 || info.work.width() < 1 || info.work.height() < 1 {
		return false
	}
	p.anchor = anchor
	setPos := user32.NewProc("SetWindowPos")
	if !p.visible {
		// First identify the destination-monitor DPI while hidden. GetDpiForWindow
		// respects the window's own PMv2 awareness, unlike GetDpiForMonitor.
		pt := info.work.center()
		setPos.Call(p.hwnd, 0, uintptr(pt.X), uintptr(pt.Y), 1, 1, 0x14)
	}
	dpi := trayWindowDPI(p.hwnd)
	height := p.layout.Height
	if height == 0 {
		height = trayCardHeight
	}
	r := trayCardBounds(anchor, info.monitor, info.work, dpi, height)
	ok, _, _ = setPos.Call(p.hwnd, ^uintptr(0), uintptr(r.Left), uintptr(r.Top), uintptr(r.width()), uintptr(r.height()), 0x10)
	if ok == 0 {
		return false
	}
	if !p.rounded {
		diameter := uintptr(trayPixels(30, dpi))
		region, _, _ := trayGDI.NewProc("CreateRoundRectRgn").Call(0, 0, uintptr(r.width()+1), uintptr(r.height()+1), diameter, diameter)
		if region != 0 {
			if ok, _, _ := user32.NewProc("SetWindowRgn").Call(p.hwnd, region, 1); ok == 0 {
				trayGDI.NewProc("DeleteObject").Call(region)
			}
		}
	}
	p.resize()
	return true
}

func (p *trayPopupWindow) applyLayout() {
	p.applyDarkMode()
	if p.acrylic {
		want := !p.layout.ClearBackdrop
		if want && !p.backdropApplied && p.dwmAttribute(38, 3) {
			p.view.script(`document.documentElement.dataset.backdrop = "acrylic"`)
			p.backdropApplied = true
		} else if !want {
			p.dwmAttribute(38, 1) // Keep accessibility modes solid at the window level, too.
			if p.backdropApplied {
				p.view.script(`delete document.documentElement.dataset.backdrop`)
				p.backdropApplied = false
			}
		}
	}
	if p.visible {
		p.place(p.anchor)
	}
}

func (p *trayPopupWindow) applyDarkMode() {
	var dark int32
	if p.layout.Height != 0 {
		if p.layout.Dark {
			dark = 1
		}
	} else {
		key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
		if err == nil {
			if value, _, err := key.GetIntegerValue("AppsUseLightTheme"); err == nil && value == 0 {
				dark = 1
			}
			key.Close()
		}
	}
	if !p.dwmAttribute(20, dark) {
		p.dwmAttribute(19, dark)
	}
}

func (p *trayPopupWindow) dwmAttribute(attribute uintptr, value int32) bool {
	set := trayDwm.NewProc("DwmSetWindowAttribute")
	if set.Find() != nil {
		return false
	}
	hr, _, _ := set.Call(p.hwnd, attribute, uintptr(unsafe.Pointer(&value)), 4)
	return int32(hr) >= 0
}

func (p *trayPopupWindow) configureMaterial() {
	p.applyDarkMode()
	version := windows.RtlGetVersion()
	if version.BuildNumber >= 22000 {
		p.rounded = p.dwmAttribute(33, 2) // DWMWA_WINDOW_CORNER_PREFERENCE / DWMWCP_ROUND
	}
	if version.BuildNumber >= 22621 && p.rounded && p.dwmAttribute(38, 3) { // DWMSBT_TRANSIENTWINDOW (acrylic)
		margins := [4]int32{-1, -1, -1, -1}
		hr, _, _ := trayDwm.NewProc("DwmExtendFrameIntoClientArea").Call(p.hwnd, uintptr(unsafe.Pointer(&margins)))
		p.acrylic = int32(hr) >= 0
		if !p.acrylic {
			p.dwmAttribute(38, 1) // DWMSBT_NONE: the page uses its solid surface.
		}
	}
}
