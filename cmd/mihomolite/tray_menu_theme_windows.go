//go:build windows

package main

import (
	"image/color"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// UxTheme's ordinals are not a public API. Use them only on Windows 11,
// where 135 is SetPreferredAppMode (on older Windows it had another ABI).
// A missing export leaves the normal native menu and light glyphs usable.
const trayDarkMenuMinBuild = 22000

type trayMenuTheme struct {
	dll                        windows.Handle
	flush, appsDark, refreshOS uintptr
}

func initTrayMenuTheme() trayMenuTheme {
	v := windows.RtlGetVersion()
	if v.MajorVersion != 10 || v.BuildNumber < trayDarkMenuMinBuild {
		return trayMenuTheme{}
	}
	dll, err := windows.LoadLibraryEx("uxtheme.dll", 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return trayMenuTheme{}
	}
	preferred, _ := windows.GetProcAddressByOrdinal(dll, 135)
	flush, _ := windows.GetProcAddressByOrdinal(dll, 136)
	appsDark, _ := windows.GetProcAddressByOrdinal(dll, 132)
	if preferred == 0 || flush == 0 || appsDark == 0 {
		windows.FreeLibrary(dll)
		return trayMenuTheme{}
	}
	refreshOS, _ := windows.GetProcAddressByOrdinal(dll, 104)
	syscall.SyscallN(preferred, 1) // AllowDark, not ForceDark: never write OS preferences.
	theme := trayMenuTheme{dll: dll, flush: flush, appsDark: appsDark, refreshOS: refreshOS}
	theme.refresh()
	return theme
}

func (t trayMenuTheme) refresh() {
	if t.refreshOS != 0 {
		syscall.SyscallN(t.refreshOS)
	}
	if t.flush != 0 {
		syscall.SyscallN(t.flush)
	}
}

func (t trayMenuTheme) close() {
	if t.dll != 0 {
		windows.FreeLibrary(t.dll)
	}
}

type trayMenuPalette struct{ text, danger, disabled color.NRGBA }

func trayMenuColors(dark bool) trayMenuPalette {
	if dark {
		return trayMenuPalette{color.NRGBA{0xee, 0xf2, 0xf8, 255}, color.NRGBA{0xff, 0x9a, 0xa8, 255}, color.NRGBA{0x96, 0xa0, 0xad, 255}}
	}
	return trayMenuPalette{color.NRGBA{0x1d, 0x27, 0x34, 255}, color.NRGBA{0xbf, 0x35, 0x47, 255}, color.NRGBA{0x82, 0x89, 0x94, 255}}
}

func trayMenuSystemColor(index uintptr) color.NRGBA {
	v, _, _ := user32.NewProc("GetSysColor").Call(index) // COLORREF (00BBGGRR).
	return color.NRGBA{R: uint8(v), G: uint8(v >> 8), B: uint8(v >> 16), A: 255}
}

func (t trayMenuTheme) palette() trayMenuPalette {
	hc := struct {
		size, flags uint32
		scheme      uintptr
	}{}
	hc.size = uint32(unsafe.Sizeof(hc))
	if ok, _, _ := user32.NewProc("SystemParametersInfoW").Call(0x0042, uintptr(hc.size), uintptr(unsafe.Pointer(&hc)), 0); ok != 0 && hc.flags&1 != 0 {
		text := trayMenuSystemColor(7)                              // COLOR_MENUTEXT
		return trayMenuPalette{text, text, trayMenuSystemColor(17)} // COLOR_GRAYTEXT
	}
	if t.appsDark != 0 {
		dark, _, _ := syscall.SyscallN(t.appsDark)
		return trayMenuColors(byte(dark) != 0) // C++ bool result, not BOOL.
	}
	return trayMenuColors(false)
}
