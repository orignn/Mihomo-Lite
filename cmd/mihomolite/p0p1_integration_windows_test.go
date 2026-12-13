//go:build windows && isolatedtest

package main

import (
	"debug/buildinfo"
	"debug/pe"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const p0p1BrowserMarker = "MIHOMOLITE_P0P1_BROWSER_RECORDER"
const p0p1BrowserOutput = "MIHOMOLITE_P0P1_BROWSER_OUTPUT"

var p0p1NamespacePattern = regexp.MustCompile("^P0P1[-A-Za-z0-9_.]+$")
var p0p1TargetNamespacePattern = regexp.MustCompile("(?:^|\\s)-X(?:=|\\s+)[\"']?main\\.instanceNamespace=([-A-Za-z0-9_.]+)[\"']?(?:\\s|$)")

type p0p1BrowserCall struct {
	Args       []string
	PID        int
	ParentPID  int
	Executable string
}

// Only the deliberately copied test runner, invoked as rundll32.exe with the
// exact namespace marker, acts as a recorder. A normal runner never exits here.
func init() {
	exe, err := os.Executable()
	// exec.Command("rundll32", ...) preserves Args[0] without .exe. Gate on
	// the actual loaded executable image, never the caller-supplied argv[0].
	if err != nil || !strings.EqualFold(filepath.Base(exe), "rundll32.exe") ||
		!p0p1NamespacePattern.MatchString(instanceNamespace) ||
		os.Getenv(p0p1BrowserMarker) != instanceNamespace {
		return
	}
	output := os.Getenv(p0p1BrowserOutput)
	if !filepath.IsAbs(output) || filepath.Base(output) != "browser-calls.jsonl" ||
		!strings.EqualFold(filepath.Clean(filepath.Dir(output)), filepath.Clean(filepath.Dir(exe))) {
		os.Exit(2)
	}
	content, err := json.Marshal(p0p1BrowserCall{Args: os.Args[1:], PID: os.Getpid(), ParentPID: os.Getppid(), Executable: exe})
	if err != nil {
		os.Exit(2)
	}
	file, err := os.OpenFile(output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(2)
	}
	_, writeErr := file.Write(append(content, '\n'))
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func p0p1BuildSetting(info *debug.BuildInfo, key string) string {
	for _, setting := range info.Settings {
		if setting.Key == key {
			return setting.Value
		}
	}
	return ""
}

func p0p1HasIsolatedTag(info *debug.BuildInfo) bool {
	for _, tag := range strings.FieldsFunc(p0p1BuildSetting(info, "-tags"), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if tag == "isolatedtest" {
			return true
		}
	}
	return false
}

// Positive binary evidence, not the mere existence of a source helper, gates
// every fixture and every private HKCU change in this file.
func p0p1RequireIsolatedLauncher(t *testing.T) string {
	t.Helper()
	if os.Getenv(launcherIntegrationGate) != "1" {
		t.Skip("opt in with " + launcherIntegrationGate + "=1 and an isolated MIHOMOLITE_TEST_LAUNCHER")
	}
	if !p0p1NamespacePattern.MatchString(instanceNamespace) {
		t.Fatalf("runner needs a nonempty, path-safe P0P1 instance namespace, got %q", instanceNamespace)
	}
	base := "Software\\MihomoLite\\Tests\\" + instanceNamespace
	if autoRunKey != base+"\\Run" || isolatedProxyRegistryPath() != base+"\\Proxy" {
		t.Fatal("runner registry backends are not confined to its private namespace")
	}
	runner, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runnerInfo, err := buildinfo.ReadFile(runner)
	if err != nil || !p0p1HasIsolatedTag(runnerInfo) {
		t.Fatalf("runner lacks positive isolatedtest build metadata: %v", err)
	}
	exe := os.Getenv("MIHOMOLITE_TEST_LAUNCHER")
	if !filepath.IsAbs(exe) {
		t.Fatal("MIHOMOLITE_TEST_LAUNCHER must be an absolute path")
	}
	info, err := buildinfo.ReadFile(exe)
	if err != nil || !p0p1HasIsolatedTag(info) {
		t.Fatalf("target lacks positive isolatedtest build metadata: %v", err)
	}
	namespaces := p0p1TargetNamespacePattern.FindAllStringSubmatch(p0p1BuildSetting(info, "-ldflags"), -1)
	if len(namespaces) != 1 || namespaces[0][1] != instanceNamespace {
		t.Fatalf("target namespace must unambiguously match runner %q; ldflags=%q", instanceNamespace, p0p1BuildSetting(info, "-ldflags"))
	}
	image, err := pe.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	var subsystem uint16
	switch header := image.OptionalHeader.(type) {
	case *pe.OptionalHeader32:
		subsystem = header.Subsystem
	case *pe.OptionalHeader64:
		subsystem = header.Subsystem
	default:
		t.Fatal("target is not a PE executable with a supported optional header")
	}
	if subsystem != 2 {
		t.Fatalf("target must be Windows GUI PE subsystem 2, got %d", subsystem)
	}
	return exe
}

func p0p1WindowPID(hwnd uintptr) uint32 {
	var pid uint32
	user32.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func p0p1TrayWindow(t *testing.T, f *launcherTestFixture) uintptr {
	t.Helper()
	select {
	case <-f.done:
		t.Fatal("owned fixture already exited")
	default:
	}
	hwnd := trayTestWindowFor(f.cmd.Process.Pid)
	if hwnd == 0 || p0p1WindowPID(hwnd) != uint32(f.cmd.Process.Pid) {
		t.Fatalf("cannot prove the %s window belongs to this fixture", trayHostClass)
	}
	if shown, _, _ := user32.NewProc("IsWindowVisible").Call(hwnd); shown != 0 {
		t.Fatal("tray host window must be hidden")
	}
	return hwnd
}

func p0p1PostOwned(t *testing.T, f *launcherTestFixture, hwnd uintptr, message uint32, wparam, lparam uintptr) {
	t.Helper()
	if hwnd == 0 || p0p1WindowPID(hwnd) != uint32(f.cmd.Process.Pid) {
		t.Fatal("refusing to post a message to an unowned window")
	}
	if result, _, err := user32.NewProc("PostMessageW").Call(hwnd, uintptr(message), wparam, lparam); result == 0 {
		t.Fatalf("PostMessageW: %v", err)
	}
}

func p0p1Send(hwnd uintptr, message uint32) (uintptr, error) {
	var result uintptr
	ok, _, err := user32.NewProc("SendMessageTimeoutW").Call(hwnd, uintptr(message), 0, 0, 0x0003, 1000, uintptr(unsafe.Pointer(&result)))
	if ok == 0 {
		return 0, fmt.Errorf("SendMessageTimeoutW %#x: %v", message, err)
	}
	return result, nil
}

func p0p1PopupFor(pid int) uintptr {
	class := windows.StringToUTF16Ptr("#32768")
	var hwnd uintptr
	for {
		hwnd, _, _ = user32.NewProc("FindWindowExW").Call(0, hwnd, uintptr(unsafe.Pointer(class)), 0)
		if hwnd == 0 || p0p1WindowPID(hwnd) == uint32(pid) {
			return hwnd
		}
	}
}

type p0p1NativeMenu struct {
	popup, handle uintptr
}

type p0p1NativeMenuItem struct {
	Title string
	ID    uint32
	State uint32
}

func p0p1OpenMenu(t *testing.T, f *launcherTestFixture) p0p1NativeMenu {
	t.Helper()
	tray := p0p1TrayWindow(t, f)
	// VERSION_4: use the (-1, -1) coordinate sentinel for the icon/cursor
	// anchor, with the icon ID in HIWORD and WM_CONTEXTMENU in LOWORD.
	p0p1PostOwned(t, f, tray, trayNotifyMessage, 0xffffffff, uintptr(trayNotifyID)<<16|0x007b)
	var menu p0p1NativeMenu
	trayTestEventually(t, 5*time.Second, "owned native tray popup and HMENU", func() bool {
		menu.popup = p0p1PopupFor(f.cmd.Process.Pid)
		if menu.popup == 0 {
			return false
		}
		var err error
		menu.handle, err = p0p1Send(menu.popup, 0x01e1) // MN_GETHMENU.
		return err == nil && menu.handle != 0
	})
	return menu
}

func p0p1CloseMenu(t *testing.T, f *launcherTestFixture, menu p0p1NativeMenu) {
	t.Helper()
	if menu.popup == 0 || p0p1WindowPID(menu.popup) != uint32(f.cmd.Process.Pid) {
		return
	}
	// EndMenu is thread-local. WM_CANCELMODE is dispatched on this fixture's
	// menu-owning thread instead of cancelling a user's unrelated popup.
	_, _ = p0p1Send(menu.popup, 0x001f)
	if tray := trayTestWindowFor(f.cmd.Process.Pid); tray != 0 && p0p1WindowPID(tray) == uint32(f.cmd.Process.Pid) {
		_, _ = p0p1Send(tray, 0x001f)
	}
	trayTestEventually(t, 3*time.Second, "owned popup cancellation", func() bool { return p0p1PopupFor(f.cmd.Process.Pid) == 0 })
}

func p0p1MenuState(handle uintptr, position int) uint32 {
	state, _, _ := user32.NewProc("GetMenuState").Call(handle, uintptr(position), 0x0400)
	return uint32(state)
}

func p0p1MenuTitle(handle uintptr, position int) string {
	var text [256]uint16
	user32.NewProc("GetMenuStringW").Call(handle, uintptr(position), uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)), 0x0400)
	return windows.UTF16ToString(text[:])
}

func p0p1AssertMenu(t *testing.T, f *launcherTestFixture) {
	t.Helper()
	state := f.state()
	if state.Version != AppVersion {
		t.Fatal("native lifecycle menu assertions require a valid current HTTP state")
	}
	type expectedItem struct {
		Title   string
		ID      uint32
		Enabled bool
	}
	connection := expectedItem{"断开连接", trayCommandDisconnect, state.CanDisconnect}
	switch {
	case state.ConnectionMode == connectionModeTun && state.Busy && !state.Running && state.CanDisconnect:
		connection.Title = "取消 TUN 连接"
	case state.ConnectionRetry.Active:
		connection.Title = "取消自动连接"
	case !state.Running:
		connection = expectedItem{"连接", trayCommandConnect, state.CanConnect && !state.Busy}
		if state.ConnectionMode == connectionModeTun {
			connection.Title = "连接 TUN"
		}
	}
	want := [...]expectedItem{
		{"打开启动器页面", trayCommandLauncher, true},
		{"打开节点面板 (Zashboard)", trayCommandPanel, trayPanelReady(state)},
		{}, // separator
		connection,
		{"重启连接", trayCommandRestart, state.Running && !state.Busy && state.ConnectionMode != connectionModeTun},
		{}, // separator
		{"退出", trayCommandQuit, true},
	}
	// The tray worker's state can lag HTTP briefly. The HMENU is built once
	// per popup, so reopen a fresh menu instead of polling a frozen snapshot.
	for deadline := time.Now().Add(5 * time.Second); ; {
		items := p0p1ReadMenu(t, f)
		var mismatch string
		for index, expected := range want {
			item := items[index]
			separator := expected.ID == 0
			if item.State == ^uint32(0) || (item.State&0x0800 != 0) != separator || item.State&8 != 0 {
				t.Fatalf("native item %d: %+v, want valid unchecked item, separator=%v", index, item, separator)
			}
			if item.Title != expected.Title || !separator && (item.ID != expected.ID || (item.State&3 == 0) != expected.Enabled) {
				mismatch = fmt.Sprintf("native item %d: %+v, want title %q ID=%d enabled=%v", index, item, expected.Title, expected.ID, expected.Enabled)
				if index != 1 && index != 3 && index != 4 {
					t.Fatal(mismatch) // Only connection-dependent rows can lag HTTP.
				}
				break
			}
		}
		if mismatch == "" {
			t.Logf("native menu snapshot: %+v", items)
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatal(mismatch)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func p0p1ReadMenu(t *testing.T, f *launcherTestFixture) (items [7]p0p1NativeMenuItem) {
	t.Helper()
	menu := p0p1OpenMenu(t, f)
	defer p0p1CloseMenu(t, f, menu)
	if count, _, _ := user32.NewProc("GetMenuItemCount").Call(menu.handle); int32(count) != int32(len(items)) {
		t.Fatalf("native tray menu has %d items, want exactly %d including separators", int32(count), len(items))
	}
	if index, _, _ := user32.NewProc("GetMenuDefaultItem").Call(menu.handle, 1, 0); int32(index) != 0 {
		t.Fatalf("native default (bold) item position = %d, want launcher at 0", int32(index))
	}
	for index := range items {
		id, _, _ := user32.NewProc("GetMenuItemID").Call(menu.handle, uintptr(index))
		items[index] = p0p1NativeMenuItem{Title: p0p1MenuTitle(menu.handle, index), ID: uint32(id), State: p0p1MenuState(menu.handle, index)}
	}
	return items
}

func p0p1Command(t *testing.T, f *launcherTestFixture, id uint32) {
	t.Helper()
	switch id {
	case trayCommandLauncher, trayCommandPanel, trayCommandConnect, trayCommandRestart, trayCommandQuit, trayCommandDisconnect:
		p0p1PostOwned(t, f, p0p1TrayWindow(t, f), 0x0111, uintptr(id), 0)
	default:
		t.Fatalf("refusing to post unknown tray command ID %d", id)
	}
}

type p0p1IconIdentifier struct {
	Size uint32
	Wnd  windows.Handle
	ID   uint32
	GUID windows.GUID
}

type p0p1Rect struct{ Left, Top, Right, Bottom int32 }

func p0p1OverflowVisibility() (known, visible bool) {
	for _, name := range []string{"NotifyIconOverflowWindow", "TopLevelWindowForOverflowXamlIsland"} {
		class := windows.StringToUTF16Ptr(name)
		var hwnd uintptr
		for {
			hwnd, _, _ = user32.NewProc("FindWindowExW").Call(0, hwnd, uintptr(unsafe.Pointer(class)), 0)
			if hwnd == 0 {
				break
			}
			known = true
			shown, _, _ := user32.NewProc("IsWindowVisible").Call(hwnd)
			visible = visible || shown != 0
		}
	}
	return
}

// HRESULT success includes S_FALSE (1), not only S_OK (0). With a closed
// overflow the shell can return a successful indicator/chevron rectangle; that
// is registration evidence, never a claim about the actual icon's pixels.
func p0p1ShellRectSucceeded(hresult uintptr, rect p0p1Rect) bool {
	return int32(uint32(hresult)) >= 0 && rect.Right > rect.Left && rect.Bottom > rect.Top
}

func TestP0P1ShellRectHRESULT(t *testing.T) {
	valid := p0p1Rect{Left: 2256, Top: 1400, Right: 2280, Bottom: 1440}
	for _, tc := range []struct {
		name   string
		result uintptr
		rect   p0p1Rect
		want   bool
	}{
		{"S_OK", 0, valid, true},
		{"S_FALSE_success", 1, valid, true},
		{"E_FAIL", 0x80004005, valid, false},
		{"empty_rectangle", 0, p0p1Rect{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := p0p1ShellRectSucceeded(tc.result, tc.rect); got != tc.want {
				t.Fatalf("HRESULT=%#x rect=%+v success=%v want=%v", tc.result, tc.rect, got, tc.want)
			}
		})
	}
}

func p0p1AssertIconRegistration(t *testing.T, f *launcherTestFixture) {
	t.Helper()
	identifier := p0p1IconIdentifier{Wnd: windows.Handle(p0p1TrayWindow(t, f)), ID: trayNotifyID}
	identifier.Size = uint32(unsafe.Sizeof(identifier))
	proc := windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconGetRect")
	if err := proc.Find(); err != nil {
		t.Fatal(err)
	}
	var rect p0p1Rect
	var hresult uintptr
	var lastError error
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		hresult, _, lastError = proc.Call(uintptr(unsafe.Pointer(&identifier)), uintptr(unsafe.Pointer(&rect)))
		if p0p1ShellRectSucceeded(hresult, rect) {
			if uint32(hresult) == 1 {
				t.Log("S_FALSE is successful registration evidence; expand overflow for actual icon/tooltip screenshots, do not capture this indicator rectangle as the icon")
			}
			t.Logf("Shell_NotifyIconGetRect HRESULT(raw)=%#x DWORD=%#08x identifier.Size=%d actualSize=%d HWND=%#x ID=%d RECT=%+v lastError=%v (registration only; no pixel/tooltip claim)", hresult, uint32(hresult), identifier.Size, unsafe.Sizeof(identifier), identifier.Wnd, identifier.ID, rect, lastError)
			return
		}
		select {
		case <-deadline.C:
			knownOverflow, visibleOverflow := p0p1OverflowVisibility()
			queryMayDependOnOverflow := uint32(hresult) == 0x80070490 || uint32(hresult) == 0x80004005 || uint32(hresult) == 0
			if !visibleOverflow && queryMayDependOnOverflow {
				t.Logf("WARNING: Shell_NotifyIconGetRect timeout with closed/unavailable overflow: HRESULT(raw)=%#x DWORD=%#08x identifier.Size=%d actualSize=%d HWND=%#x ID=%d RECT=%+v lastError=%v overflowClassKnown=%v. Registration is NOT verified by this helper; continue menu/settings/browser checks, and use the separate bounded visual probe for icon evidence.", hresult, uint32(hresult), identifier.Size, unsafe.Sizeof(identifier), identifier.Wnd, identifier.ID, rect, lastError, knownOverflow)
				return
			}
			t.Fatalf("Shell_NotifyIconGetRect timeout: HRESULT(raw)=%#x DWORD=%#08x identifier.Size=%d actualSize=%d HWND=%#x ID=%d RECT=%+v lastError=%v overflowClassKnown=%v overflowVisible=%v; no unsupported/absent inference", hresult, uint32(hresult), identifier.Size, unsafe.Sizeof(identifier), identifier.Wnd, identifier.ID, rect, lastError, knownOverflow, visibleOverflow)
		case <-ticker.C:
		}
	}
}

func p0p1AwaitSettings(t *testing.T, f *launcherTestFixture, autoStart, silentStart bool) {
	t.Helper()
	want := fmt.Sprintf("/api/settings, /api/state and persisted settings (autoStart=%t silentStart=%t)", autoStart, silentStart)
	trayTestEventually(t, 5*time.Second, want, func() bool {
		resp, err := f.client.Get(f.url + "/api/settings")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		// Pointer fields distinguish an explicit false from a missing/null setting.
		var live RuntimeSettingsPatch
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&live) != nil ||
			live.AutoStart == nil || *live.AutoStart != autoStart ||
			live.SilentStart == nil || *live.SilentStart != silentStart {
			return false
		}
		state := f.state()
		saved, err := LoadSettings(filepath.Join(f.dir, "launcher.json"))
		return err == nil && state.Version == AppVersion && state.AutoStart == autoStart && state.SilentStart == silentStart &&
			saved.AutoStart == autoStart && saved.SilentStart == silentStart
	})
}

func p0p1AssertRegistration(t *testing.T, exe string, enabled bool) {
	t.Helper()
	p0p1RequireIsolatedLauncher(t)
	entry, err := readAutoStartRegistration()
	if err != nil {
		t.Fatal(err)
	}
	if enabled {
		want := "\"" + exe + "\" --silent"
		if !entry.Exists || entry.Kind != registry.SZ || !strings.EqualFold(entry.Value, want) {
			t.Fatalf("private Run entry=%+v, want REG_SZ %q", entry, want)
		}
	} else if entry.Exists {
		t.Fatalf("disabled private Run entry still exists: %+v", entry)
	}
}

func TestP0P1IsolatedLauncherSafety(t *testing.T) {
	exe := p0p1RequireIsolatedLauncher(t)
	t.Logf("positive isolated binary evidence: target=%s namespace=%s private Run=%s", exe, instanceNamespace, autoRunKey)
}

func TestP0P1IsolatedLauncherTrayAndLogs(t *testing.T) {
	f := startIsolatedTestLauncher(t, true)
	p0p1AssertIconRegistration(t, f)
	p0p1AssertMenu(t, f)
	f.assertNoConsoleHelper(t)
	f.request(t, http.MethodPut, "/api/settings", `{"silentStart":true}`)
	p0p1AwaitSettings(t, f, false, true)
	f.request(t, http.MethodGet, "/", "")
	f.client.CloseIdleConnections()
	p0p1TrayWindow(t, f)
	logs, err := filepath.Glob(filepath.Join(f.dir, "logs", "launcher-*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("expected one durable launcher log, got %d: %v", len(logs), err)
	}
	content, err := os.ReadFile(logs[0])
	if err != nil || !strings.Contains(string(content), "launcher "+AppVersion+" start") {
		t.Fatalf("missing launcher session start record: %v", err)
	}
	p0p1Command(t, f, trayCommandQuit)
	f.waitExit(t)
}

func TestP0P1TrayRuntimeSettings(t *testing.T) {
	p0p1RequireIsolatedLauncher(t)
	before, err := readAutoStartRegistration()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := restoreAutoStartRegistration(before); err != nil {
			t.Errorf("restore original private Run registration: %v", err)
		}
	})
	if err := setAutoStart(false); err != nil {
		t.Fatal(err)
	}
	f := startIsolatedTestLauncher(t, true)
	p0p1AssertIconRegistration(t, f)
	p0p1AwaitSettings(t, f, false, false)
	p0p1AssertMenu(t, f)
	f.assertNoConsoleHelper(t)

	for _, enabled := range []bool{true, false, true, false} {
		f.request(t, http.MethodPut, "/api/settings", fmt.Sprintf(`{"autoStart":%t}`, enabled))
		p0p1AwaitSettings(t, f, enabled, false)
		p0p1AssertRegistration(t, f.exe, enabled)
	}
	f.request(t, http.MethodPut, "/api/settings", `{"silentStart":true}`)
	p0p1AwaitSettings(t, f, false, true)
	p0p1AssertMenu(t, f)
	f.request(t, http.MethodPut, "/api/settings", `{"silentStart":false}`)
	p0p1AwaitSettings(t, f, false, false)
	p0p1Command(t, f, trayCommandQuit)
	f.waitExit(t)
	t.Log("five native actions, live and persisted settings, private Run toggles and tray Quit verified")
}

func p0p1BrowserEnvironment(original []string, recorderDir, output string) []string {
	result := make([]string, 0, len(original)+4)
	for _, variable := range original {
		name, _, _ := strings.Cut(variable, "=")
		switch strings.ToUpper(name) {
		case "PATH", "MIHOMOLITE_NO_BROWSER", "MIHOMOLITE_NO_PAUSE", p0p1BrowserMarker, p0p1BrowserOutput:
			continue
		}
		result = append(result, variable)
	}
	return append(result, "PATH="+recorderDir+string(os.PathListSeparator)+os.Getenv("PATH"), "MIHOMOLITE_NO_PAUSE=1", p0p1BrowserMarker+"="+instanceNamespace, p0p1BrowserOutput+"="+output)
}

// Intercept URL dispatch with a recorder under the fixture's private PATH.
func p0p1StartBrowserFixture(t *testing.T, cliSilent, rememberedSilent bool) (*launcherTestFixture, string) {
	t.Helper()
	p0p1RequireIsolatedLauncher(t)
	runner, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	recorderDir := t.TempDir()
	binary, err := os.ReadFile(runner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recorderDir, "rundll32.exe"), binary, 0700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(recorderDir, "browser-calls.jsonl")
	return startLauncherFixture(t, cliSilent, rememberedSilent, p0p1BrowserEnvironment(os.Environ(), recorderDir, output)), output
}

func p0p1BrowserCalls(output string) ([]p0p1BrowserCall, error) {
	content, err := os.ReadFile(output)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result []p0p1BrowserCall
	for _, line := range strings.Split(strings.TrimSpace(string(content)), "\n") {
		if line == "" {
			continue
		}
		var call p0p1BrowserCall
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			return nil, err
		}
		result = append(result, call)
	}
	return result, nil
}

func p0p1AssertQuiet(t *testing.T, f *launcherTestFixture, output string, alreadyOpened int) {
	t.Helper()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		f.assertNoConsoleHelper(t)
		calls, err := p0p1BrowserCalls(output)
		if err != nil || len(calls) != alreadyOpened {
			t.Fatalf("unexpected browser recorder call count %d, want %d: %v", len(calls), alreadyOpened, err)
		}
		select {
		case <-f.done:
			t.Fatal("fixture unexpectedly exited")
		case <-timer.C:
			return
		case <-ticker.C:
		}
	}
}

func p0p1AssertBrowserOpen(t *testing.T, f *launcherTestFixture, output string) {
	t.Helper()
	var calls []p0p1BrowserCall
	trayTestEventually(t, 5*time.Second, "browser recorder invocation", func() bool {
		var err error
		calls, err = p0p1BrowserCalls(output)
		return err == nil && len(calls) > 0
	})
	if len(calls) != 1 || calls[0].ParentPID != f.cmd.Process.Pid || len(calls[0].Args) != 2 || calls[0].Args[0] != "url.dll,FileProtocolHandler" || calls[0].Args[1] != f.url+"/" || !strings.EqualFold(filepath.Base(calls[0].Executable), "rundll32.exe") {
		t.Fatalf("browser dispatch did not come from the running fixture with its actual management URL: %+v", calls)
	}
	p0p1AssertQuiet(t, f, output, 1)
}

func p0p1DuplicateLaunch(t *testing.T, f *launcherTestFixture, silent bool) {
	t.Helper()
	args := []string{"--dir", f.dir}
	if silent {
		args = append(args, "--silent")
	}
	second := exec.Command(f.exe, args...)
	second.Dir, second.Env, second.SysProcAttr = f.dir, f.cmd.Env, hiddenProcessAttrs()
	if err := second.Run(); err != nil {
		t.Fatalf("owned duplicate launch: %v", err)
	}
}

func TestP0P1BrowserAndSilentStartup(t *testing.T) {
	p0p1RequireIsolatedLauncher(t)
	t.Run("normal-opens-management-page-without-helper", func(t *testing.T) {
		f, output := p0p1StartBrowserFixture(t, false, false)
		p0p1AssertBrowserOpen(t, f, output)
		p0p1Command(t, f, trayCommandQuit)
		f.waitExit(t)
	})
	t.Run("silent-duplicate-then-explicit-reopen", func(t *testing.T) {
		f, output := p0p1StartBrowserFixture(t, true, false)
		p0p1AssertQuiet(t, f, output, 0)
		p0p1DuplicateLaunch(t, f, true)
		p0p1AssertQuiet(t, f, output, 0)
		p0p1DuplicateLaunch(t, f, false)
		p0p1AssertBrowserOpen(t, f, output)
		p0p1Command(t, f, trayCommandQuit)
		f.waitExit(t)
	})
	t.Run("remembered-preference-only-suppresses-initial-open", func(t *testing.T) {
		f, output := p0p1StartBrowserFixture(t, false, true)
		p0p1AwaitSettings(t, f, false, true)
		p0p1AssertQuiet(t, f, output, 0)
		p0p1DuplicateLaunch(t, f, false)
		p0p1AssertBrowserOpen(t, f, output)
		p0p1Command(t, f, trayCommandQuit)
		f.waitExit(t)
	})
}
