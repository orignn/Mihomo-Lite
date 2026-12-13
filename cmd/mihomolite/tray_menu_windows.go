//go:build windows

package main

import (
	"fmt"
	"image/color"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	trayMIIMState  = 0x0001
	trayMIIMID     = 0x0002
	trayMIIMString = 0x0040
	trayMIIMBitmap = 0x0080
	trayMIIMFType  = 0x0100
	trayMFTSep     = 0x0800
	trayMFSOff     = 0x0003
	trayTPMFlags   = 0x0020 | 0x0002 | 0x0080 | 0x0100 // BOTTOMALIGN | RIGHTBUTTON | NONOTIFY | RETURNCMD
)

// Win32 MENUITEMINFOW. Go inserts native pointer alignment padding on x64.
type trayMenuItemInfo struct {
	size, mask, itemType, state, id uint32
	subMenu, checked, unchecked     uintptr
	data                            uintptr
	text                            *uint16
	textLen                         uint32
	bitmap                          uintptr
}

type trayMenuBitmapKey struct {
	glyph trayMenuIcon
	tint  color.NRGBA
}

type trayMenuBitmapCache struct {
	pixels  int
	palette trayMenuPalette
	handles map[trayMenuBitmapKey]uintptr
}

func (c *trayMenuBitmapCache) reset() {
	for _, h := range c.handles {
		freeTrayMenuIcon(h)
	}
	*c = trayMenuBitmapCache{}
}

func (c *trayMenuBitmapCache) use(dpi uint32, palette trayMenuPalette) {
	pixels := min(64, max(12, int(trayPixels(16, dpi))))
	if c.pixels == pixels && c.palette == palette {
		return
	}
	c.reset()
	c.pixels, c.palette = pixels, palette
	c.handles = make(map[trayMenuBitmapKey]uintptr)
}

func (c *trayMenuBitmapCache) bitmap(item trayMenuItem) uintptr {
	if c == nil || c.handles == nil || item.icon == 0 {
		return 0
	}
	tint := c.palette.text
	if !item.enabled {
		tint = c.palette.disabled
	} else if item.danger {
		tint = c.palette.danger
	}
	key := trayMenuBitmapKey{item.icon, tint}
	if h := c.handles[key]; h != 0 {
		return h
	}
	h, err := makeTrayMenuIcon(item.icon, c.pixels, tint)
	if err == nil {
		c.handles[key] = h
	}
	return h // No icon is better than no menu if GDI resources are unavailable.
}

var (
	trayCreatePopupMenu = user32.NewProc("CreatePopupMenu")
	trayDestroyMenu     = user32.NewProc("DestroyMenu")
	trayInsertMenuItem  = user32.NewProc("InsertMenuItemW")
	traySetMenuDefault  = user32.NewProc("SetMenuDefaultItem")
	trayTrackPopupMenu  = user32.NewProc("TrackPopupMenuEx")
	trayEndMenu         = user32.NewProc("EndMenu")
)

func buildTrayMenu(items [7]trayMenuItem, icons *trayMenuBitmapCache) (uintptr, error) {
	menu, _, err := trayCreatePopupMenu.Call()
	if menu == 0 {
		return 0, fmt.Errorf("CreatePopupMenu: %w", err)
	}
	for i, row := range items {
		mi := trayMenuItemInfo{size: uint32(unsafe.Sizeof(trayMenuItemInfo{})), mask: trayMIIMFType}
		if row.id == 0 {
			mi.itemType = trayMFTSep
		} else {
			mi.mask |= trayMIIMID | trayMIIMState | trayMIIMString
			mi.id = row.id
			mi.text = windows.StringToUTF16Ptr(row.label)
			if !row.enabled {
				mi.state = trayMFSOff
			}
			if mi.bitmap = icons.bitmap(row); mi.bitmap != 0 {
				mi.mask |= trayMIIMBitmap
			}
		}
		if ok, _, e := trayInsertMenuItem.Call(menu, uintptr(i), 1, uintptr(unsafe.Pointer(&mi))); ok == 0 {
			trayDestroyMenu.Call(menu)
			return 0, fmt.Errorf("InsertMenuItemW(%d): %w", i, e)
		}
	}
	if ok, _, e := traySetMenuDefault.Call(menu, uintptr(trayCommandLauncher), 0); ok == 0 {
		trayDestroyMenu.Call(menu)
		return 0, fmt.Errorf("SetMenuDefaultItem: %w", e)
	}
	return menu, nil
}

func (t *nativeTray) showMenu(anchor trayPoint) {
	if t.inMenu || t.closing {
		return
	}
	trayHideCardForMenu()
	// Move the invisible owner to the target monitor so Win32 chooses that
	// monitor's menu DPI (and our bitmap size matches). This never activates it.
	user32.NewProc("SetWindowPos").Call(t.hwnd, 0, uintptr(anchor.X), uintptr(anchor.Y), 1, 1, 0x0014)
	st := t.state.Load()
	items := trayMenuItems(*st)
	t.menuIcons.use(trayWindowDPI(t.hwnd), t.menuTheme.palette())
	menu, err := buildTrayMenu(items, &t.menuIcons)
	if err != nil {
		t.app.logger.Warn("无法创建右键托盘菜单", "error", err)
		return
	}
	t.inMenu = true // TrackPopupMenuEx runs a nested message loop.
	procSetForegroundWindow.Call(t.hwnd)
	cmd, _, _ := trayTrackPopupMenu.Call(menu, trayTPMFlags, uintptr(anchor.X), uintptr(anchor.Y), t.hwnd, 0)
	trayPost(t.hwnd, 0, 0) // WM_NULL required after a notification-area popup.
	trayDestroyMenu.Call(menu)
	t.inMenu = false
	if t.menuStyleDirty {
		t.refreshMenuStyle()
	}
	if t.closing {
		trayPostQuit.Call(0)
		return
	}
	if cmd != 0 {
		for _, row := range items {
			if uintptr(row.id) == cmd && row.enabled {
				t.queueCommand(row.id)
				break
			}
		}
	}
}

func (t *nativeTray) refreshMenuStyle() {
	if t.inMenu {
		// HMENU still references its images; never free them from a reentrant
		// WM_SETTINGCHANGE during tracking. Apply the new theme on return.
		t.menuStyleDirty = true
		return
	}
	if t.menuStyleRefreshing {
		return
	}
	t.menuStyleRefreshing = true
	defer func() { t.menuStyleRefreshing = false }()
	t.menuStyleDirty = false
	t.menuTheme.refresh()
	t.menuIcons.reset()
}
