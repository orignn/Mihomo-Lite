//go:build windows

package main

import (
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/windows"
)

// NOTIFYICONDATAW, including the final Vista+ fields and native pointer padding.
type trayNotifyData struct {
	size                 uint32
	hwnd                 uintptr
	uid, flags, callback uint32
	icon                 uintptr
	tip                  [128]uint16
	state, stateMask     uint32
	info                 [256]uint16
	timeoutOrVersion     uint32
	infoTitle            [64]uint16
	infoFlags            uint32
	guid                 windows.GUID
	balloonIcon          uintptr
}

const trayNotifyFlags = 0x0001 | 0x0002 | 0x0004 | 0x0080 // MESSAGE | ICON | TIP | SHOWTIP

var (
	trayShell32    = windows.NewLazySystemDLL("shell32.dll")
	trayNotifyIcon = trayShell32.NewProc("Shell_NotifyIconW")
	trayGetIconBox = trayShell32.NewProc("Shell_NotifyIconGetRect")
)

func trayShellNotify(op uintptr, data *trayNotifyData) bool {
	data.size = uint32(unsafe.Sizeof(*data))
	ok, _, _ := trayNotifyIcon.Call(op, uintptr(unsafe.Pointer(data)))
	return ok != 0
}

func (t *nativeTray) iconData() (trayNotifyData, string) {
	st := *t.state.Load()
	d := trayNotifyData{hwnd: t.hwnd, uid: trayNotifyID, flags: trayNotifyFlags, callback: trayNotifyMessage, icon: t.iconGray}
	if trayConnected(st) && t.iconGreen != 0 {
		d.icon = t.iconGreen
	}
	if d.icon == 0 {
		d.icon, _, _ = user32.NewProc("LoadIconW").Call(0, 32512) // Shared IDI_APPLICATION fallback.
	}
	tip := trayStatusTooltip(st)
	copy(d.tip[:len(d.tip)-1], windows.StringToUTF16(tip))
	return d, tip
}

func (t *nativeTray) recoverIcon() {
	d, tip := t.iconData()
	previous := t.notification
	// NIM_ADD after Explorer restart; accept an existing icon after a duplicate
	// or DPI-related TaskbarCreated broadcast.
	t.notification = trayShellNotify(0, &d) || trayShellNotify(1, &d)
	if !t.notification {
		t.version4 = false
		return
	}
	d.timeoutOrVersion = 4              // NOTIFYICON_VERSION_4
	t.version4 = trayShellNotify(4, &d) // NIM_SETVERSION after every NIM_ADD.
	t.iconLast, t.tipLast = d.icon, tip
	if !previous {
		t.app.logger.Info("系统托盘已就绪", "notificationVersion4", t.version4)
	}
}

func (t *nativeTray) updateIcon() {
	if !t.notification {
		t.recoverIcon()
		return
	}
	d, tip := t.iconData()
	if d.icon == t.iconLast && tip == t.tipLast {
		return
	}
	if trayShellNotify(1, &d) { // NIM_MODIFY
		t.iconLast, t.tipLast = d.icon, tip
	} else {
		t.recoverIcon()
	}
}

func trayIconRect(hwnd uintptr) (rect trayRect, ok bool) {
	id := struct {
		size uint32
		hwnd uintptr
		uid  uint32
		guid windows.GUID
	}{hwnd: hwnd, uid: trayNotifyID}
	id.size = uint32(unsafe.Sizeof(id))
	if trayGetIconBox.Find() == nil {
		hr, _, _ := trayGetIconBox.Call(uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&rect)))
		ok = int32(hr) >= 0 && rect.width() > 0 && rect.height() > 0
	}
	return
}

func trayCursor() (pt trayPoint) {
	user32.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
	return pt
}

// Load an ICO's native image without writing a temporary .ico file. Prefer an
// unscaled 32-pixel image, retaining the previous gray and green artwork.
func trayLoadIcon(ico []byte) uintptr {
	if len(ico) < 6 || binary.LittleEndian.Uint32(ico[:4]) != 0x00010000 {
		return 0
	}
	n := int(binary.LittleEndian.Uint16(ico[4:6]))
	if n > (len(ico)-6)/16 {
		return 0
	}
	best, score := []byte(nil), 1000
	for i := range n {
		entry := ico[6+16*i:][:16]
		size, offset := uint64(binary.LittleEndian.Uint32(entry[8:12])), uint64(binary.LittleEndian.Uint32(entry[12:16]))
		if size == 0 || offset < uint64(6+16*n) || offset+size > uint64(len(ico)) {
			continue
		}
		pick := int(entry[0])
		if pick == 0 {
			pick = 256
		}
		delta := pick - 32
		if delta < 0 {
			delta = -2 * delta // Prefer downsampling over upsampling.
		}
		if delta < score {
			best, score = ico[offset:offset+size], delta
		}
	}
	if best == nil {
		return 0
	}
	h, _, _ := user32.NewProc("CreateIconFromResourceEx").Call(uintptr(unsafe.Pointer(&best[0])), uintptr(len(best)), 1, 0x00030000, 0, 0, 0)
	return h
}
