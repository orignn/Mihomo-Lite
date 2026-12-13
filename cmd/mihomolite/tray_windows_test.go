//go:build windows

package main

import (
	"image/color"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestTrayMenuCommandQueueRetainsVerbsWhileBusy(t *testing.T) {
	tray := nativeTray{commands: make(chan uint32, trayCommandQueue)}
	verbs := []uint32{trayCommandLauncher, trayCommandPanel, trayCommandConnect, trayCommandRestart, trayCommandDisconnect}
	for _, cmd := range verbs {
		tray.queueCommand(cmd) // No worker is awaiting the click yet.
	}
	tray.queueCommand(0)
	tray.queueCommand(1005) // Retired show command
	tray.queueCommand(1008) // Retired hide command
	tray.queueCommand(1010)
	if len(tray.commands) != len(verbs) {
		t.Fatal("a menu command was lost or an unknown command was enqueued")
	}
	for _, want := range verbs {
		if got := <-tray.commands; got != want {
			t.Fatalf("command order/verb changed: got %d, want %d", got, want)
		}
	}
}

func TestTrayMenuConnectionStateAndRevalidation(t *testing.T) {
	const panel = "http://127.0.0.1:17531/ui/"
	for _, tt := range []struct {
		name         string
		state        State
		label        string
		id           uint32
		connect      bool
		restart      bool
		panelEnabled bool
	}{
		{"empty", State{}, "连接", trayCommandConnect, false, false, false},
		{"connectable", State{CanConnect: true}, "连接", trayCommandConnect, true, false, false},
		{"system-not-ready", State{Running: true, CanDisconnect: true, PanelURL: panel}, "断开连接", trayCommandDisconnect, true, true, false},
		{"system-ready", State{Running: true, CanDisconnect: true, PanelReady: true, HasPanelURL: true, PanelURL: panel}, "断开连接", trayCommandDisconnect, true, true, true},
		{"system-busy", State{Running: true, Busy: true}, "断开连接", trayCommandDisconnect, false, false, false},
		{"tun-idle", State{ConnectionMode: connectionModeTun, CanConnect: true}, "连接 TUN", trayCommandConnect, true, false, false},
		{"tun-setup", State{ConnectionMode: connectionModeTun, Busy: true, CanDisconnect: true}, "取消 TUN 连接", trayCommandDisconnect, true, false, false},
		{"tun-awaiting", State{ConnectionMode: connectionModeTun, Running: true, HasPanelURL: true, PanelURL: panel}, "断开连接", trayCommandDisconnect, false, false, false},
		{"tun-ready", State{ConnectionMode: connectionModeTun, Running: true, TunEnabled: true, CanDisconnect: true, PanelReady: true, HasPanelURL: true, PanelURL: panel}, "断开连接", trayCommandDisconnect, true, false, true},
		{"cancel-retry", State{ConnectionRetry: ConnectionRetryState{Active: true, Waiting: true}, CanDisconnect: true}, "取消自动连接", trayCommandDisconnect, true, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			items := trayMenuItems(tt.state)
			row := items[3]
			if row.id != tt.id || row.label != tt.label || row.enabled != tt.connect || row.danger != (tt.id == trayCommandDisconnect) {
				t.Fatalf("wrong connect row: %+v", row)
			}
			if items[1].enabled != tt.panelEnabled || items[4].enabled != tt.restart || items[6].id != trayCommandQuit || !items[6].enabled || !items[6].danger {
				t.Fatalf("wrong panel/restart/quit state: %+v", items)
			}
			other := trayCommandConnect
			if tt.id == trayCommandConnect {
				other = trayCommandDisconnect
			}
			if trayMenuCommandAllowed(other, tt.state) || trayMenuCommandAllowed(tt.id, tt.state) != tt.connect || trayMenuCommandAllowed(trayCommandRestart, tt.state) != tt.restart || trayMenuCommandAllowed(trayCommandPanel, tt.state) != tt.panelEnabled {
				t.Fatal("dispatch did not revalidate the exact selected verb")
			}
		})
	}
}

func TestTrayNativeMenuABI(t *testing.T) {
	wantMenu, wantNotify := uintptr(80), uintptr(976)
	if unsafe.Sizeof(uintptr(0)) == 4 {
		wantMenu, wantNotify = 48, 956
	}
	if unsafe.Sizeof(trayMenuItemInfo{}) != wantMenu || unsafe.Sizeof(trayNotifyData{}) != wantNotify || trayNotifyFlags&0x80 == 0 {
		t.Fatal("Windows menu/notification ABI or NIF_SHOWTIP is incorrect")
	}
	var icons trayMenuBitmapCache
	defer icons.reset()
	icons.use(96, trayMenuColors(false))
	items := trayMenuItems(State{})
	h, err := buildTrayMenu(items, &icons)
	if err != nil {
		t.Fatal(err)
	}
	defer trayDestroyMenu.Call(h)
	if n, _, _ := user32.NewProc("GetMenuItemCount").Call(h); n != 7 {
		t.Fatalf("expected five actions and two separators, got %d native rows", n)
	}
	if id, _, _ := user32.NewProc("GetMenuDefaultItem").Call(h, 0, 0); id != uintptr(trayCommandLauncher) {
		t.Fatalf("unexpected bold default item: %d", id)
	}
	labels := [...]string{"打开启动器页面", "打开节点面板 (Zashboard)", "", "连接", "重启连接", "", "退出"}
	getItem := user32.NewProc("GetMenuItemInfoW")
	for i, label := range labels {
		var text [128]uint16
		mi := trayMenuItemInfo{size: uint32(wantMenu), mask: trayMIIMFType | trayMIIMID | trayMIIMState | trayMIIMString | trayMIIMBitmap, text: &text[0], textLen: uint32(len(text))}
		if ok, _, err := getItem.Call(h, uintptr(i), 1, uintptr(unsafe.Pointer(&mi))); ok == 0 {
			t.Fatalf("native row %d: %v", i, err)
		}
		if label == "" {
			if mi.itemType&trayMFTSep == 0 || mi.bitmap != 0 {
				t.Fatalf("row %d is not a plain separator: %+v", i, mi)
			}
			continue
		}
		if got := windows.UTF16ToString(text[:]); got != label || mi.id != items[i].id || (mi.state&trayMFSOff == 0) != items[i].enabled || mi.bitmap == 0 {
			t.Fatalf("native row %d: label %q, info %+v", i, got, mi)
		}
	}
}

func TestTrayMenuBitmapCacheThemeAndDPI(t *testing.T) {
	var icons trayMenuBitmapCache
	defer icons.reset()
	light, dark := trayMenuColors(false), trayMenuColors(true)
	if light.text != (color.NRGBA{R: 0x1d, G: 0x27, B: 0x34, A: 255}) || light.danger != (color.NRGBA{R: 0xbf, G: 0x35, B: 0x47, A: 255}) || dark.text != (color.NRGBA{R: 0xee, G: 0xf2, B: 0xf8, A: 255}) || dark.danger != (color.NRGBA{R: 0xff, G: 0x9a, B: 0xa8, A: 255}) {
		t.Fatal("menu palettes do not match the requested colors")
	}
	icons.use(96, light)
	row := trayMenuItems(State{})[6]
	h := icons.bitmap(row)
	icons.use(96, light)
	if h == 0 || icons.bitmap(row) != h || icons.pixels != 16 {
		t.Fatal("unchanged menu style did not reuse the native bitmap")
	}
	icons.use(144, dark)
	if icons.pixels != 24 || len(icons.handles) != 0 || icons.bitmap(row) == 0 || icons.handles[trayMenuBitmapKey{row.icon, dark.danger}] == 0 {
		t.Fatal("theme/DPI change did not replace the icons")
	}
}

func trayTestNotification(event uint16, pt trayPoint) (uintptr, uintptr) {
	return uintptr(uint16(pt.X)) | uintptr(uint16(pt.Y))<<16, uintptr(trayNotifyID)<<16 | uintptr(event)
}

func TestTrayNotificationAndLegacyFallback(t *testing.T) {
	pt := trayPoint{-1210, 609}
	for _, want := range []uint16{traySelect, trayKeySelect, trayContextMenu, trayLeftButtonUp} {
		wp, lp := trayTestNotification(want, pt)
		if event, xy, positioned := decodeTrayNotification(true, wp, lp); event != want || xy != pt || !positioned {
			t.Fatalf("misdecoded version 4 event %x at %+v, positioned=%t", event, xy, positioned)
		}
		if event, _, _ := decodeTrayNotification(true, wp, lp+(1<<16)); event != 0 {
			t.Fatal("accepted the wrong notification icon ID")
		}
	}
	wp, lp := trayTestNotification(trayContextMenu, trayPoint{-1, -1})
	if event, _, positioned := decodeTrayNotification(true, wp, lp); event != trayContextMenu || positioned {
		t.Fatal("keyboard context menu must use the icon/cursor fallback anchor")
	}
	for legacy, want := range map[uintptr]uint16{trayLeftButtonUp: trayLeftButtonUp, trayRightButtonUp: trayContextMenu} {
		if event, _, positioned := decodeTrayNotification(false, trayNotifyID, legacy); event != want || positioned {
			t.Fatalf("misdecoded legacy mouse event: %x", event)
		}
	}
	wp, lp = trayTestNotification(trayRightButtonUp, pt)
	if event, _, _ := decodeTrayNotification(true, wp, lp); event != 0 {
		t.Fatal("raw version 4 right-release must not open a second menu")
	}
	var selection trayMouseSelection
	now := time.Now()
	if !selection.accept(trayLeftButtonUp, now) || selection.accept(traySelect, now.Add(time.Millisecond)) || !selection.accept(trayLeftButtonUp, now.Add(2*time.Millisecond)) || !selection.accept(trayKeySelect, now.Add(3*time.Millisecond)) || !selection.accept(traySelect, now.Add(4*time.Millisecond)) {
		t.Fatal("mouse duplicate suppression ate a real repeat or a keyboard activation")
	}
}

func TestTrayLoadsEmbeddedNotificationIcons(t *testing.T) {
	for _, data := range [][]byte{trayIconGray, trayIconGreen} {
		h := trayLoadIcon(data)
		if h == 0 {
			t.Fatal("could not load embedded tray artwork")
		}
		if ok, _, err := user32.NewProc("DestroyIcon").Call(h); ok == 0 {
			t.Fatal(err)
		}
	}
	if trayLoadIcon([]byte{0, 0, 1, 0, 1, 0}) != 0 {
		t.Fatal("accepted a truncated embedded icon")
	}
}
