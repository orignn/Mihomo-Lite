//go:build windows && amd64

package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestTrayWebView2OriginAndLayout(t *testing.T) {
	key := strings.Repeat("a", 64)
	for _, path := range []string{
		"http://127.0.0.1:17531/tray#" + key,
		"http://127.0.0.1:80/tray#" + key,
	} {
		request, source, ok := trayWVPageURLs(path)
		if !ok || source != request || strings.Contains(source, "#") {
			t.Fatal("expected a canonical, fragment-free document origin")
		}
	}
	for _, path := range []string{
		"http://localhost:17531/tray#" + key,
		"http://127.0.0.1:17531/?target=/tray#" + key,
		"http://127.0.0.1:17531/tray?other=1#" + key,
		"http://127.0.0.1:17531/tray#trayKey=" + key,
	} {
		if _, _, ok := trayWVPageURLs(path); ok {
			t.Fatal("accepted an unexpected navigation destination")
		}
	}
	if layout, ok := parseTrayViewLayout(`{"type":"layout","height":354,"dark":false,"clearBackdrop":true}`); !ok || layout != (trayViewLayout{354, false, true}) {
		t.Fatalf("valid renderer layout rejected: %+v", layout)
	}
	for _, msg := range []string{
		`{"type":"quit","height":354,"dark":false,"clearBackdrop":true}`,
		`{"type":"layout","height":10,"dark":false,"clearBackdrop":true}`,
		`{"type":"layout","height":3000,"dark":true,"clearBackdrop":true}`,
		`{"type":"layout","height":354,"dark":false}`,
	} {
		if _, ok := parseTrayViewLayout(msg); ok {
			t.Fatalf("accepted invalid renderer message %s", msg)
		}
	}
}

// Uses the real Shell window, WebView2 Runtime, embedded HTML/JS, and application
// routes, but not main(), mihomo, a registry writer, or a system proxy. The
// private fixture drives only controls with no effect outside the test process.
func TestTrayWebView2NativeSmoke(t *testing.T) {
	if os.Getenv("MIHOMOLITE_TRAY_NATIVE_SMOKE") != "1" {
		t.Skip("requires explicit isolated WebView2 desktop smoke opt-in")
	}
	a := httpTestApplication(t)
	// The official loader stays mapped until process exit, so keep this fixture
	// under the caller's isolated TEMP instead of deleting it in t.TempDir cleanup.
	dataDir, err := os.MkdirTemp(os.TempDir(), "tray-smoke-data-")
	if err != nil {
		t.Fatal(err)
	}
	a.dataDir = dataDir
	ctx, stop := context.WithCancel(context.Background())
	a.lifecycleContext = ctx
	server := httptest.NewUnstartedServer(nil)
	host := server.Listener.Addr().String()
	session, err := newTrayCardSession(host)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	a.trayCard = session
	session.invoke = func(action string) error { return a.runTrayCardAction(action, server.URL+"/", stop) }
	var step atomic.Int32
	var observed atomic.Pointer[string]
	routes := a.Routes()
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tray.js":
			serveTrayCardScript(w, r)
			_, _ = io.WriteString(w, `
let smokePrevious = -1;
setInterval(async () => {
  const next = Number(await (await fetch('/__tray-smoke-step', { cache: 'no-store' })).text());
  if (next <= smokePrevious) return;
  smokePrevious = next;
  const el = id => document.getElementById(id);
  if (next === 1) el('settingsSummary').click();
  if (next === 2) el('settingsSummary').click();
  if (next === 3) document.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', bubbles:true}));
  if (next === 4) el('quitApp').click();
  if (next === 5) el('cancelQuit').click();
  if (next === 6) { el('quitApp').click(); el('confirmQuit').click(); }
  const facts = 'step=' + next + ' mode=' + document.documentElement.dataset.trayMode +
    ' settingsOpen=' + el('settingsGroup').open + ' height=' + el('trayCard').getBoundingClientRect().height;
  await fetch('/__tray-smoke-observed', { method: 'POST', body: facts });
}, 150);
`)
		case "/__tray-smoke-step":
			w.Header().Set("Cache-Control", "no-store")
			_, _ = fmt.Fprint(w, step.Load())
		case "/__tray-smoke-observed":
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256))
			if r.Method == http.MethodPost && err == nil {
				facts := string(data)
				observed.Store(&facts)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			routes.ServeHTTP(w, r)
		}
	})
	server.Start()
	defer server.Close()
	done := make(chan struct{})
	go func() { defer close(done); runTray(ctx, a, server.URL+"/", stop) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("tray STA did not shut down")
		}
	})
	defer stop()
	await := func(what string, predicate func() bool) {
		t.Helper()
		deadline := time.Now().Add(18 * time.Second)
		for time.Now().Before(deadline) {
			if predicate() {
				return
			}
			select {
			case <-done:
				t.Fatalf("tray exited before %s", what)
			case <-time.After(40 * time.Millisecond):
			}
		}
		facts := "no page observation"
		if last := observed.Load(); last != nil {
			facts = *last
		}
		t.Fatalf("timed out: %s (%s); tray log: %+v", what, facts, a.logStore.Entries())
	}
	visible := func(hwnd uintptr) bool {
		ok, _, _ := user32.NewProc("IsWindowVisible").Call(hwnd)
		return ok != 0
	}
	bounds := func(hwnd uintptr) (b trayRect) {
		user32.NewProc("GetWindowRect").Call(hwnd, uintptr(unsafe.Pointer(&b)))
		return b
	}
	await("WebView2 ready while hidden", func() bool { return session.window.Load() != 0 })
	hwnd, icon := session.window.Load(), trayTestWindowFor(os.Getpid())
	if visible(hwnd) || icon == 0 {
		t.Fatal("tray hwnd missing, or the card was shown at startup")
	}
	logVersion := windows.RtlGetVersion()
	t.Logf("Windows build %d; card prewarmed hidden", logVersion.BuildNumber)
	leftClick := func() {
		postTrayTestEvent(t, icon, traySelect)
		await("card visible after Shell left-click notification", func() bool { return visible(hwnd) })
	}
	leftClick()
	dpi, _, _ := user32.NewProc("GetDpiForWindow").Call(hwnd)
	compact := bounds(hwnd)
	if compact.width() != trayPixels(trayCardWidth, uint32(dpi)) || compact.height() < trayPixels(150, uint32(dpi)) {
		t.Fatalf("unexpected compact bounds: %+v, DPI %d", compact, dpi)
	}
	step.Store(1)
	await("settings expansion increases the native window height", func() bool { return bounds(hwnd).height() > compact.height()+30 })
	t.Logf("native compact %d×%d; expanded %d×%d; DPI %d", compact.width(), compact.height(), bounds(hwnd).width(), bounds(hwnd).height(), dpi)
	step.Store(2)
	await("settings collapse restores compact height", func() bool { return bounds(hwnd).height() == compact.height() })
	step.Store(3)
	await("DOM Escape hides via the authorized native HTTP bridge", func() bool { return !visible(hwnd) })
	leftClick()
	if !trayPost(hwnd, 0x0006, 0) { // WM_ACTIVATE / WA_INACTIVE
		t.Fatal("cannot simulate outside activation")
	}
	await("outside activation hides the card", func() bool { return !visible(hwnd) })
	postTrayTestEvent(t, icon, trayKeySelect)
	await("keyboard activation opens the card", func() bool { return visible(hwnd) })
	postTrayTestEvent(t, icon, trayContextMenu)
	await("right click replaces the card with the owned native menu", func() bool {
		return trayTestPopup() != 0 && !visible(hwnd)
	})
	popup := trayTestPopup()
	postTrayTestMessage(t, popup, 0x0100, 0x1b, 0) // WM_KEYDOWN / VK_ESCAPE
	await("Escape dismisses the native menu", func() bool { return trayTestPopup() == 0 })
	leftClick()
	step.Store(4)
	await("quit confirmation expands without quitting", func() bool { return bounds(hwnd).height() > compact.height() })
	step.Store(5)
	await("cancel quit restores compact height", func() bool { return bounds(hwnd).height() == compact.height() })
	step.Store(6)
	select {
	case <-done:
		if ctx.Err() == nil || session.window.Load() != 0 || visible(hwnd) {
			t.Fatal("authorized quit did not cancel and close the owned tray")
		}
	case <-time.After(12 * time.Second):
		t.Fatal("authorized quit did not finish")
	}
}

func trayTestOwnsWindow(hwnd uintptr) bool {
	var owner uint32
	user32.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&owner)))
	return hwnd != 0 && owner == uint32(os.Getpid())
}

func trayTestPopup() uintptr {
	class := windows.StringToUTF16Ptr("#32768")
	find := user32.NewProc("FindWindowExW")
	for hwnd := uintptr(0); ; {
		hwnd, _, _ = find.Call(0, hwnd, uintptr(unsafe.Pointer(class)), 0)
		if hwnd == 0 {
			return 0
		}
		if trayTestOwnsWindow(hwnd) {
			if visible, _, _ := user32.NewProc("IsWindowVisible").Call(hwnd); visible != 0 {
				return hwnd
			}
		}
	}
}

func trayTestMenuHandle(popup uintptr) (menu uintptr) {
	if !trayTestOwnsWindow(popup) {
		return 0
	}
	if ok, _, _ := user32.NewProc("SendMessageTimeoutW").Call(popup, 0x01e1, 0, 0, 0x0003, 400, uintptr(unsafe.Pointer(&menu))); ok == 0 {
		return 0
	}
	return menu
}

func postTrayTestMessage(t *testing.T, hwnd, message, wp, lp uintptr) {
	t.Helper()
	if !trayTestOwnsWindow(hwnd) {
		t.Fatal("refusing to send a tray test message to an unowned window")
	}
	if ok, _, err := user32.NewProc("PostMessageW").Call(hwnd, message, wp, lp); ok == 0 {
		t.Fatal(err)
	}
}

func postTrayTestEvent(t *testing.T, tray uintptr, event uint16) {
	t.Helper()
	wp, lp := trayTestNotification(event, trayPoint{-1, -1})
	postTrayTestMessage(t, tray, trayNotifyMessage, wp, lp)
}

// Exercises the real popup without creating a WebView, configuring a core,
// changing desktop preferences, or starting the regular main() entry point.
func TestTrayMenuFallbackNativeSmoke(t *testing.T) {
	if os.Getenv("MIHOMOLITE_TRAY_NATIVE_SMOKE") != "1" {
		t.Skip("requires explicit isolated Win32 desktop smoke opt-in")
	}
	a := httpTestApplication(t)
	ctx, stop := context.WithCancel(context.Background())
	a.lifecycleContext = ctx
	done := make(chan struct{})
	var exits atomic.Int32
	go func() {
		defer close(done)
		runTray(ctx, a, "", func() { exits.Add(1); stop() })
	}()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("fallback tray STA did not shut down")
		}
	})
	var owner uintptr
	trayTestEventually(t, 5*time.Second, "native icon registered with the Windows Shell", func() bool {
		owner = trayTestWindowFor(os.Getpid())
		if owner == 0 {
			return false
		}
		for _, row := range a.logStore.Entries() {
			if row.Message == "系统托盘已就绪" {
				return true
			}
		}
		return false
	})
	open := func(event uint16) uintptr {
		t.Helper()
		postTrayTestEvent(t, owner, event)
		var popup, menu uintptr
		trayTestEventually(t, 4*time.Second, "owned native popup without WebView2", func() bool {
			popup = trayTestPopup()
			menu = trayTestMenuHandle(popup)
			return menu != 0
		})
		n, _, _ := user32.NewProc("GetMenuItemCount").Call(menu)
		last, _, _ := user32.NewProc("GetMenuItemID").Call(menu, 6)
		if n != 7 || last != uintptr(trayCommandQuit) {
			t.Fatal("the fallback popup did not contain the five commands and two separators")
		}
		return popup
	}
	popup := open(trayContextMenu)
	postTrayTestMessage(t, popup, 0x0100, 0x1b, 0) // Escape dismisses the real menu loop.
	trayTestEventually(t, 3*time.Second, "Escape closes the popup", func() bool { return trayTestPopup() == 0 })
	open(trayContextMenu)
	postTrayTestMessage(t, owner, 0x001f, 0, 0) // WM_CANCELMODE on the owning thread.
	trayTestEventually(t, 3*time.Second, "modal cancellation closes the popup", func() bool { return trayTestPopup() == 0 })
	popup = open(traySelect) // Left falls back when no WebView2 card is available.
	menu := trayTestMenuHandle(popup)
	postTrayTestMessage(t, popup, 0x0100, 0x26, 0) // VK_UP wraps to the last enabled row.
	trayTestEventually(t, 2*time.Second, "native keyboard highlight on Quit", func() bool {
		state, _, _ := user32.NewProc("GetMenuState").Call(menu, 6, 0x0400)
		return uint32(state) != 0xffffffff && state&0x0080 != 0
	})
	postTrayTestMessage(t, popup, 0x0100, 0x0d, 0) // Enter commits the native menu command.
	select {
	case <-done:
		if exits.Load() != 1 || ctx.Err() == nil || trayTestWindowFor(os.Getpid()) != 0 {
			t.Fatal("the native quit command did not use the one-shot shutdown path")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the native quit selection did not leave the tray message loop")
	}
	t.Log("native right menu, Escape, left fallback, and keyboard selection of Quit passed")
}
