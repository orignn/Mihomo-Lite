//go:build windows && amd64

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The vtable slots and IIDs below are from Microsoft.Web.WebView2 1.0.2903.40,
// build/native/include/WebView2.h. This adapter uses the Windows x64 ABI, not
// the x86 or ARM64 calling conventions for by-value structs.
const (
	trayWVQueryInterface = 0
	trayWVAddRef         = 1
	trayWVRelease        = 2

	trayWVCreateController = 3 // ICoreWebView2Environment

	trayWVPutVisible = 4  // ICoreWebView2Controller::put_IsVisible
	trayWVPutBounds  = 6  // ICoreWebView2Controller::put_Bounds
	trayWVMoveFocus  = 12 // ICoreWebView2Controller::MoveFocus
	trayWVAddKey     = 19 // ICoreWebView2Controller::add_AcceleratorKeyPressed
	trayWVNotifyMove = 23 // ICoreWebView2Controller::NotifyParentWindowPositionChanged
	trayWVClose      = 24 // ICoreWebView2Controller::Close
	trayWVGetCore    = 25 // ICoreWebView2Controller::get_CoreWebView2
	trayWVPutColor   = 27 // ICoreWebView2Controller2::put_DefaultBackgroundColor
	trayWVPutDrop    = 37 // ICoreWebView2Controller4::put_AllowExternalDrop

	trayWVGetSettings      = 3  // ICoreWebView2::get_Settings
	trayWVGetSource        = 4  // ICoreWebView2::get_Source
	trayWVNavigate         = 5  // ICoreWebView2::Navigate
	trayWVAddNavStarting   = 7  // ICoreWebView2::add_NavigationStarting
	trayWVAddNavCompleted  = 15 // ICoreWebView2::add_NavigationCompleted
	trayWVAddFrameStarting = 17 // ICoreWebView2::add_FrameNavigationStarting
	trayWVAddPermission    = 23 // ICoreWebView2::add_PermissionRequested
	trayWVAddProcessFailed = 25 // ICoreWebView2::add_ProcessFailed
	trayWVExecuteScript    = 29 // ICoreWebView2::ExecuteScript
	trayWVAddMessage       = 34 // ICoreWebView2::add_WebMessageReceived
	trayWVAddNewWindow     = 44 // ICoreWebView2::add_NewWindowRequested

	trayWVArgsGetURI        = 3 // ICoreWebView2NavigationStartingEventArgs
	trayWVArgsGetRedirect   = 5 // ICoreWebView2NavigationStartingEventArgs
	trayWVArgsPutCancel     = 8 // ICoreWebView2NavigationStartingEventArgs
	trayWVArgsGetStartID    = 9 // ICoreWebView2NavigationStartingEventArgs
	trayWVArgsGetSuccess    = 3 // ICoreWebView2NavigationCompletedEventArgs
	trayWVArgsGetCompleteID = 5 // ICoreWebView2NavigationCompletedEventArgs
	trayWVArgsPutHandled    = 6 // ICoreWebView2NewWindowRequestedEventArgs
	trayWVArgsPutState      = 7 // ICoreWebView2PermissionRequestedEventArgs
	trayWVArgsGetKeyKind    = 3 // ICoreWebView2AcceleratorKeyPressedEventArgs
	trayWVArgsGetVirtualKey = 4 // ICoreWebView2AcceleratorKeyPressedEventArgs
	trayWVArgsPutKeyHandled = 8 // ICoreWebView2AcceleratorKeyPressedEventArgs

	trayWVENoInterface = 0x80004002
	trayWVEPointer     = 0x80004003
	trayWVEFail        = 0x80004005
)

var (
	trayWVIIDUnknown     = windows.GUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	trayWVIIDEnvHandler  = windows.GUID{Data1: 0x4e8a3389, Data2: 0xc9d8, Data3: 0x4bd2, Data4: [8]byte{0xb6, 0xb5, 0x12, 0x4f, 0xee, 0x6c, 0xc1, 0x4d}}
	trayWVIIDCtrlHandler = windows.GUID{Data1: 0x6c4819f3, Data2: 0xc9b7, Data3: 0x4260, Data4: [8]byte{0x81, 0x27, 0xc9, 0xf5, 0xbd, 0xe7, 0xf6, 0x8c}}
	trayWVIIDCtrl2       = windows.GUID{Data1: 0xc979903e, Data2: 0xd4ca, Data3: 0x4228, Data4: [8]byte{0x92, 0xeb, 0x47, 0xee, 0x3f, 0xa9, 0x6e, 0xab}}
	trayWVIIDCtrl4       = windows.GUID{Data1: 0x97d418d5, Data2: 0xa426, Data3: 0x4e49, Data4: [8]byte{0xa1, 0x51, 0xe1, 0xa1, 0x0f, 0x32, 0x7d, 0x9e}}
	trayWVIIDSettings3   = windows.GUID{Data1: 0xfdb5ab74, Data2: 0xaf33, Data3: 0x4854, Data4: [8]byte{0x84, 0xf0, 0x0a, 0x63, 0x1d, 0xeb, 0x5e, 0xba}}
	trayWVIIDNavStarting = windows.GUID{Data1: 0x9adbe429, Data2: 0xf36d, Data3: 0x432b, Data4: [8]byte{0x9d, 0xdc, 0xf8, 0x88, 0x1f, 0xbd, 0x76, 0xe3}}
	trayWVIIDNavComplete = windows.GUID{Data1: 0xd33a35bf, Data2: 0x1c49, Data3: 0x4f98, Data4: [8]byte{0x93, 0xab, 0, 0x6e, 0x05, 0x33, 0xfe, 0x1c}}
	trayWVIIDNewWindow   = windows.GUID{Data1: 0xd4c185fe, Data2: 0xc81c, Data3: 0x4989, Data4: [8]byte{0x97, 0xaf, 0x2d, 0x3f, 0xa7, 0xab, 0x56, 0x51}}
	trayWVIIDPermission  = windows.GUID{Data1: 0x15e1c6a3, Data2: 0xc72a, Data3: 0x4df3, Data4: [8]byte{0x91, 0xd7, 0xd0, 0x97, 0xfb, 0xec, 0x6b, 0xfd}}
	trayWVIIDProcessFail = windows.GUID{Data1: 0x79e0aea4, Data2: 0x990b, Data3: 0x42d9, Data4: [8]byte{0xaa, 0x1d, 0x0f, 0xcc, 0x2e, 0x5b, 0xc7, 0xf1}}
	trayWVIIDMessage     = windows.GUID{Data1: 0x57213f19, Data2: 0x00e6, Data3: 0x49fa, Data4: [8]byte{0x8e, 0x07, 0x89, 0x8e, 0xa0, 0x1e, 0xcb, 0xd2}}
	trayWVIIDKey         = windows.GUID{Data1: 0xb29c7e28, Data2: 0xfa79, Data3: 0x41a8, Data4: [8]byte{0x8e, 0x44, 0x65, 0x81, 0x1c, 0x76, 0xdc, 0xb2}}
)

type trayWVCom struct{ vtable *uintptr }

func (c *trayWVCom) method(slot uintptr) uintptr {
	return *(*uintptr)(unsafe.Add(unsafe.Pointer(c.vtable), slot*unsafe.Sizeof(uintptr(0))))
}

// For Go pointers, convert directly in the SyscallN expression, not in a
// variadic uintptr wrapper. This lets the compiler keep the arguments alive.
func trayWVCall(c *trayWVCom, slot uintptr) uintptr {
	hr, _, _ := syscall.SyscallN(c.method(slot), uintptr(unsafe.Pointer(c)))
	return hr
}

func trayWVCallValue(c *trayWVCom, slot, value uintptr) uintptr {
	hr, _, _ := syscall.SyscallN(c.method(slot), uintptr(unsafe.Pointer(c)), value)
	return hr
}

func trayWVCallPtr[T any](c *trayWVCom, slot uintptr, value *T) uintptr {
	hr, _, _ := syscall.SyscallN(c.method(slot), uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(value)))
	return hr
}

func trayWVCheckHRESULT(hr uintptr, operation string) error {
	// HRESULT is a signed 32-bit LONG. S_FALSE is success and GetLastError
	// is not part of the contract for these calls.
	if int32(hr) < 0 {
		return fmt.Errorf("WebView2 %s: HRESULT 0x%08x", operation, uint32(hr))
	}
	return nil
}

func trayWVCheckObject(hr uintptr, object *trayWVCom, operation string) error {
	if err := trayWVCheckHRESULT(hr, operation); err != nil {
		return err
	}
	if object == nil {
		return trayWVCheckHRESULT(trayWVEPointer, operation)
	}
	return nil
}

func (c *trayWVCom) query(iid *windows.GUID, operation string) (*trayWVCom, error) {
	var out *trayWVCom
	hr, _, _ := syscall.SyscallN(c.method(trayWVQueryInterface), uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	return out, trayWVCheckObject(hr, out, operation)
}

func trayWVString(c *trayWVCom, slot uintptr, operation string) (string, error) {
	var out *uint16
	hr := trayWVCallPtr(c, slot, &out)
	if out != nil {
		defer windows.CoTaskMemFree(unsafe.Pointer(out))
	}
	if err := trayWVCheckHRESULT(hr, operation); err != nil {
		return "", err
	}
	return windows.UTF16PtrToString(out), nil
}

// Native code only sees a pinned, one-word COM object pointing to a static
// vtable. The Go closure and refcount are kept outside the ABI object. IUnknown
// can be used by other threads; WebView2 delivers Invoke on the owning STA.
type trayWVHandler struct {
	pin    runtime.Pinner
	refs   uintptr
	iid    windows.GUID
	invoke func(uintptr, *trayWVCom) uintptr
}

var trayWVHandlers = struct {
	sync.Mutex
	entries map[*trayWVCom]*trayWVHandler
}{entries: make(map[*trayWVCom]*trayWVHandler)}

var trayWVHandlerVTable = [...]uintptr{
	windows.NewCallback(trayWVHandlerQuery),
	windows.NewCallback(trayWVHandlerAddRef),
	windows.NewCallback(trayWVHandlerRelease),
	windows.NewCallback(trayWVHandlerInvoke),
}

func trayWVNewHandler(iid windows.GUID, invoke func(uintptr, *trayWVCom) uintptr) *trayWVCom {
	object := &trayWVCom{vtable: &trayWVHandlerVTable[0]}
	h := &trayWVHandler{refs: 1, iid: iid, invoke: invoke}
	h.pin.Pin(object)
	trayWVHandlers.Lock()
	trayWVHandlers.entries[object] = h
	trayWVHandlers.Unlock()
	return object
}

func trayWVHandlerQuery(object *trayWVCom, iid *windows.GUID, out **trayWVCom) uintptr {
	if out == nil {
		return trayWVEPointer
	}
	*out = nil
	if iid == nil {
		return trayWVEPointer
	}
	trayWVHandlers.Lock()
	defer trayWVHandlers.Unlock()
	if h := trayWVHandlers.entries[object]; h != nil && (*iid == trayWVIIDUnknown || *iid == h.iid) {
		h.refs++
		*out = object
		return 0
	}
	return trayWVENoInterface
}

func trayWVHandlerAddRef(object *trayWVCom) uintptr {
	trayWVHandlers.Lock()
	defer trayWVHandlers.Unlock()
	if h := trayWVHandlers.entries[object]; h != nil {
		h.refs++
		return h.refs
	}
	return 0
}

func trayWVHandlerRelease(object *trayWVCom) uintptr {
	trayWVHandlers.Lock()
	defer trayWVHandlers.Unlock()
	if h := trayWVHandlers.entries[object]; h != nil {
		h.refs--
		if h.refs == 0 {
			delete(trayWVHandlers.entries, object)
			h.pin.Unpin()
		}
		return h.refs
	}
	return 0
}

func trayWVHandlerInvoke(object *trayWVCom, statusOrSender uintptr, arg *trayWVCom) uintptr {
	trayWVHandlers.Lock()
	h := trayWVHandlers.entries[object]
	trayWVHandlers.Unlock()
	if h != nil {
		// All handlers have two ABI arguments after this, either (HRESULT,
		// interface*) or (interface*, eventArgs*). We never use the sender.
		return h.invoke(statusOrSender, arg)
	}
	return trayWVEFail
}

type trayWVRegistration struct {
	target *trayWVCom
	remove uintptr
	token  int64 // EventRegistrationToken.value; passed by value on x64
}

// A renderer message can only request a bounded height and the two visual flags.
// Native desktop commands use the separately capability-checked HTTP route.
type trayViewLayout struct {
	Height              int32
	Dark, ClearBackdrop bool
}

func parseTrayViewLayout(raw string) (trayViewLayout, bool) {
	if len(raw) > 256 {
		return trayViewLayout{}, false
	}
	var msg struct {
		Type          string `json:"type"`
		Height        int32  `json:"height"`
		Dark          *bool  `json:"dark"`
		ClearBackdrop *bool  `json:"clearBackdrop"`
	}
	if json.Unmarshal([]byte(raw), &msg) != nil || msg.Type != "layout" || msg.Height < 100 || msg.Height > 2000 || msg.Dark == nil || msg.ClearBackdrop == nil {
		return trayViewLayout{}, false
	}
	return trayViewLayout{msg.Height, *msg.Dark, *msg.ClearBackdrop}, true
}

type trayWebView struct {
	hwnd                  uintptr
	pageURL, requestURL   string // navigation with key; exact request without fragment
	sourceURL             string // same document after history.replaceState
	transparent           bool
	ready                 func(error)
	hide                  func()
	layout                func(trayViewLayout)
	environment           *trayWVCom
	controller            *trayWVCom
	core                  *trayWVCom
	events                []trayWVRegistration
	width, height         int32
	wantsVisible          bool
	navigationID          uint64
	navigating, loaded    bool
	layoutSeen, announced bool
	closed, failed        bool
}

func trayWVPageURLs(raw string) (requestURL, sourceURL string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Opaque != "" || u.User != nil || u.Hostname() != "127.0.0.1" ||
		u.Path != "/tray" || u.RawPath != "" || u.ForceQuery || u.RawQuery != "" || u.RawFragment != "" {
		return "", "", false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 || u.Host != "127.0.0.1:"+strconv.Itoa(port) {
		return "", "", false
	}
	key := u.Fragment
	if len(key) != 64 {
		return "", "", false
	}
	for i := range len(key) {
		if ch := key[i]; !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return "", "", false
		}
	}
	if u.String() != raw {
		return "", "", false
	}
	// Chromium may omit the default HTTP port in a canonical URI.
	if port == 80 {
		u.Host = "127.0.0.1"
	}
	u.Fragment = ""
	requestURL = u.String()
	u.RawQuery = ""
	return requestURL, u.String(), true
}

// Call on the initialized STA that owns hwnd and pumps Win32 messages. There
// is no nested pump or synchronous wait. ready(nil) follows the successful
// initial navigation. A later runtime failure may send one ready(error).
// Both callbacks must only notify the owner (e.g. PostMessage), not tear down
// the controller or dispatch nested messages from inside the COM callback.
func newTrayWebView(createEnvironment, hwnd uintptr, profileDir, pageURL string, transparent bool, ready func(error), hide func(), layout func(trayViewLayout)) (*trayWebView, error) {
	if createEnvironment == 0 || hwnd == 0 || profileDir == "" || ready == nil {
		return nil, errors.New("WebView2 environment, host or profile is unavailable")
	}
	profile, err := windows.UTF16PtrFromString(profileDir)
	if err != nil {
		return nil, errors.New("WebView2 profile path is invalid")
	}
	requestURL, sourceURL, ok := trayWVPageURLs(pageURL)
	if !ok {
		return nil, errors.New("WebView2 tray destination is invalid")
	}
	v := &trayWebView{hwnd: hwnd, pageURL: pageURL, requestURL: requestURL, sourceURL: sourceURL, transparent: transparent, ready: ready, hide: hide, layout: layout}
	handler := trayWVNewHandler(trayWVIIDEnvHandler, v.environmentCreated)
	// nil browserExecutableFolder selects the installed Runtime. The SDK
	// loader AddRefs its completion handler when it queues the async call.
	hr, _, _ := syscall.SyscallN(createEnvironment, 0, uintptr(unsafe.Pointer(profile)), 0, uintptr(unsafe.Pointer(handler)))
	trayWVHandlerRelease(handler)
	if err := trayWVCheckHRESULT(hr, "CreateCoreWebView2EnvironmentWithOptions"); err != nil {
		v.close()
		return nil, err
	}
	return v, nil
}

func (v *trayWebView) environmentCreated(status uintptr, environment *trayWVCom) uintptr {
	if v.closed || v.failed {
		return 0
	}
	if err := trayWVCheckObject(status, environment, "environment completion"); err != nil {
		v.fail(err)
		return 0
	}
	trayWVCall(environment, trayWVAddRef)
	v.environment = environment
	handler := trayWVNewHandler(trayWVIIDCtrlHandler, v.controllerCreated)
	hr, _, _ := syscall.SyscallN(environment.method(trayWVCreateController), uintptr(unsafe.Pointer(environment)), v.hwnd, uintptr(unsafe.Pointer(handler)))
	trayWVHandlerRelease(handler)
	v.fail(trayWVCheckHRESULT(hr, "CreateCoreWebView2Controller"))
	return 0
}

func (v *trayWebView) controllerCreated(status uintptr, controller *trayWVCom) uintptr {
	err := trayWVCheckObject(status, controller, "controller completion")
	if v.closed || v.failed {
		if err == nil {
			// The callback argument is borrowed; Close, but do not Release it.
			trayWVCall(controller, trayWVClose)
		}
		return 0
	}
	if err != nil {
		v.fail(err)
		return 0
	}
	trayWVCall(controller, trayWVAddRef)
	v.controller = controller
	v.fail(v.configure())
	return 0
}

func (v *trayWebView) fail(err error) {
	if err != nil && !v.closed && !v.failed {
		v.failed = true
		v.ready(err)
	}
}

func (v *trayWebView) configure() error {
	if err := trayWVCheckHRESULT(trayWVCallValue(v.controller, trayWVPutVisible, 0), "put_IsVisible"); err != nil {
		return err
	}
	if v.transparent {
		controller2, err := v.controller.query(&trayWVIIDCtrl2, "QueryInterface(ICoreWebView2Controller2)")
		if err != nil {
			return err
		}
		// COREWEBVIEW2_COLOR is four bytes (A,R,G,B), passed by value.
		hr := trayWVCallValue(controller2, trayWVPutColor, 0)
		trayWVCall(controller2, trayWVRelease)
		if err := trayWVCheckHRESULT(hr, "put_DefaultBackgroundColor"); err != nil {
			return err
		}
	}
	controller4, err := v.controller.query(&trayWVIIDCtrl4, "QueryInterface(ICoreWebView2Controller4)")
	if err != nil {
		return err
	}
	hr := trayWVCallValue(controller4, trayWVPutDrop, 0)
	trayWVCall(controller4, trayWVRelease)
	if err := trayWVCheckHRESULT(hr, "put_AllowExternalDrop"); err != nil {
		return err
	}

	var core *trayWVCom
	hr = trayWVCallPtr(v.controller, trayWVGetCore, &core)
	if err := trayWVCheckObject(hr, core, "get_CoreWebView2"); err != nil {
		return err
	}
	v.core = core
	if err := trayWVConfigureSettings(core); err != nil {
		return err
	}
	if err := v.bindEvents(); err != nil {
		return err
	}
	if err := v.applyBounds(); err != nil {
		return err
	}

	page, err := windows.UTF16PtrFromString(v.pageURL)
	if err != nil {
		return errors.New("WebView2 tray destination is invalid")
	}
	return trayWVCheckHRESULT(trayWVCallPtr(core, trayWVNavigate, page), "Navigate")
}

func trayWVConfigureSettings(core *trayWVCom) error {
	var settings *trayWVCom
	hr := trayWVCallPtr(core, trayWVGetSettings, &settings)
	if err := trayWVCheckObject(hr, settings, "get_Settings"); err != nil {
		return err
	}
	defer trayWVCall(settings, trayWVRelease)
	for _, setting := range [...]struct {
		slot uintptr
		name string
	}{
		{8, "put_AreDefaultScriptDialogsEnabled"},
		{10, "put_IsStatusBarEnabled"}, {12, "put_AreDevToolsEnabled"},
		{14, "put_AreDefaultContextMenusEnabled"}, {16, "put_AreHostObjectsAllowed"},
		{18, "put_IsZoomControlEnabled"}, {20, "put_IsBuiltInErrorPageEnabled"},
	} {
		if err := trayWVCheckHRESULT(trayWVCallValue(settings, setting.slot, 0), setting.name); err != nil {
			return err
		}
	}
	// Only the filtered tray layout message below is accepted; there are no host objects.
	if err := trayWVCheckHRESULT(trayWVCallValue(settings, 6, 1), "put_IsWebMessageEnabled"); err != nil {
		return err
	}
	settings3, err := settings.query(&trayWVIIDSettings3, "QueryInterface(ICoreWebView2Settings3)")
	if err != nil {
		return err
	}
	defer trayWVCall(settings3, trayWVRelease)
	return trayWVCheckHRESULT(trayWVCallValue(settings3, 24, 0), "put_AreBrowserAcceleratorKeysEnabled")
}

func (v *trayWebView) on(target *trayWVCom, add uintptr, iid windows.GUID, name string, fn func(*trayWVCom) uintptr) error {
	handler := trayWVNewHandler(iid, func(_ uintptr, args *trayWVCom) uintptr {
		if v.closed {
			return 0
		}
		return fn(args)
	})
	var token int64
	hr, _, _ := syscall.SyscallN(target.method(add), uintptr(unsafe.Pointer(target)), uintptr(unsafe.Pointer(handler)), uintptr(unsafe.Pointer(&token)))
	trayWVHandlerRelease(handler) // a successful add holds the COM reference
	if err := trayWVCheckHRESULT(hr, name); err != nil {
		return err
	}
	// In WebView2.h each selected remove method immediately follows add.
	v.events = append(v.events, trayWVRegistration{target, add + 1, token})
	return nil
}

func (v *trayWebView) bindEvents() error {
	for _, event := range [...]struct {
		add  uintptr
		iid  windows.GUID
		name string
		fn   func(*trayWVCom) uintptr
	}{
		{trayWVAddNavStarting, trayWVIIDNavStarting, "add_NavigationStarting", v.navigationStarting},
		{trayWVAddNavCompleted, trayWVIIDNavComplete, "add_NavigationCompleted", v.navigationCompleted},
		{trayWVAddMessage, trayWVIIDMessage, "add_WebMessageReceived", v.webMessage},
		{trayWVAddFrameStarting, trayWVIIDNavStarting, "add_FrameNavigationStarting", func(args *trayWVCom) uintptr {
			return v.block(args, trayWVArgsPutCancel, 1, "cancel frame navigation")
		}},
		{trayWVAddNewWindow, trayWVIIDNewWindow, "add_NewWindowRequested", func(args *trayWVCom) uintptr {
			return v.block(args, trayWVArgsPutHandled, 1, "block new window")
		}},
		{trayWVAddPermission, trayWVIIDPermission, "add_PermissionRequested", func(args *trayWVCom) uintptr {
			return v.block(args, trayWVArgsPutState, 2, "deny permission") // COREWEBVIEW2_PERMISSION_STATE_DENY
		}},
		{trayWVAddProcessFailed, trayWVIIDProcessFail, "add_ProcessFailed", func(*trayWVCom) uintptr {
			v.fail(errors.New("WebView2 browser or renderer process failed"))
			return 0
		}},
	} {
		if err := v.on(v.core, event.add, event.iid, event.name, event.fn); err != nil {
			return err
		}
	}
	if v.hide != nil {
		return v.on(v.controller, trayWVAddKey, trayWVIIDKey, "add_AcceleratorKeyPressed", v.keyPressed)
	}
	return nil
}

func (v *trayWebView) block(args *trayWVCom, slot, value uintptr, operation string) uintptr {
	hr := uintptr(trayWVEPointer)
	if args != nil {
		hr = trayWVCallValue(args, slot, value)
	}
	v.fail(trayWVCheckHRESULT(hr, operation))
	return hr
}

func (v *trayWebView) navigationStarting(args *trayWVCom) uintptr {
	if args != nil && !v.failed && !v.navigating {
		uri, err := trayWVString(args, trayWVArgsGetURI, "get navigation URI")
		if err != nil {
			v.fail(err)
		} else if v.initialURI(uri) {
			var isRedirected int32
			hr := trayWVCallPtr(args, trayWVArgsGetRedirect, &isRedirected)
			if err := trayWVCheckHRESULT(hr, "get_IsRedirected"); err != nil {
				v.fail(err)
			} else if isRedirected == 0 {
				hr = trayWVCallPtr(args, trayWVArgsGetStartID, &v.navigationID)
				if err := trayWVCheckHRESULT(hr, "get starting navigation ID"); err == nil {
					v.navigating = true
					return 0
				} else {
					v.fail(err)
				}
			}
		}
	}
	// No redirects, additional documents, or different ports/paths. History
	// replaceState is a same-document change, not another NavigationStarting.
	return v.block(args, trayWVArgsPutCancel, 1, "cancel top-level navigation")
}

func (v *trayWebView) initialURI(uri string) bool {
	// Compare exact strings. Some Runtime versions can report only the
	// network destination, which intentionally excludes the key fragment.
	_, fragment, _ := strings.Cut(v.pageURL, "#")
	return uri == v.pageURL || uri == v.requestURL || uri == v.requestURL+"#"+fragment
}

func (v *trayWebView) navigationCompleted(args *trayWVCom) uintptr {
	if !v.navigating || v.loaded || v.failed {
		return 0
	}
	if args == nil {
		v.fail(errors.New("WebView2 navigation completed without event arguments"))
		return 0
	}
	var id uint64
	if err := trayWVCheckHRESULT(trayWVCallPtr(args, trayWVArgsGetCompleteID, &id), "get completed navigation ID"); err != nil {
		v.fail(err)
		return 0
	}
	if id != v.navigationID {
		return 0
	}
	var success int32
	if err := trayWVCheckHRESULT(trayWVCallPtr(args, trayWVArgsGetSuccess, &success), "get_IsSuccess"); err != nil {
		v.fail(err)
		return 0
	}
	if success == 0 {
		v.fail(errors.New("WebView2 tray navigation did not succeed"))
		return 0
	}
	source, err := trayWVString(v.core, trayWVGetSource, "get document source")
	if err != nil {
		v.fail(err)
		return 0
	}
	if !v.initialURI(source) && source != v.sourceURL {
		v.fail(errors.New("WebView2 tray navigation finished at an unexpected destination"))
		return 0
	}
	v.loaded = true
	v.maybeReady()
	return 0
}

func (v *trayWebView) webMessage(args *trayWVCom) uintptr {
	if args == nil || v.failed || !v.navigating {
		return 0
	}
	source, err := trayWVString(args, 3, "get message source")
	if err != nil || source != v.sourceURL {
		return 0
	}
	raw, err := trayWVString(args, 4, "get message JSON")
	if err != nil {
		return 0
	}
	if layout, ok := parseTrayViewLayout(raw); ok {
		if v.layout != nil {
			v.layout(layout)
		}
		v.layoutSeen = true
		v.maybeReady()
	}
	return 0
}

func (v *trayWebView) maybeReady() {
	if !v.failed && !v.announced && v.loaded && v.layoutSeen {
		v.announced = true
		v.pageURL, v.requestURL = "", "" // Drop the native copy of the fragment URL.
		v.ready(nil)
	}
}

// These scripts are fixed strings owned by the launcher; no URI, message or
// application data is interpolated into the renderer.
func (v *trayWebView) script(script string) {
	if v == nil || v.closed || v.failed || !v.loaded {
		return
	}
	code := windows.StringToUTF16Ptr(script)
	syscall.SyscallN(v.core.method(trayWVExecuteScript), uintptr(unsafe.Pointer(v.core)), uintptr(unsafe.Pointer(code)), 0)
}

func (v *trayWebView) keyPressed(args *trayWVCom) uintptr {
	if args == nil || v.failed {
		return 0
	}
	var kind, key uint32
	if int32(trayWVCallPtr(args, trayWVArgsGetKeyKind, &kind)) < 0 || kind != 0 || // KEY_DOWN
		int32(trayWVCallPtr(args, trayWVArgsGetVirtualKey, &key)) < 0 || key != 0x1b { // VK_ESCAPE
		return 0
	}
	hr := trayWVCallValue(args, trayWVArgsPutKeyHandled, 1)
	if int32(hr) >= 0 {
		// Windowed WebView2 invokes this synchronously; only post a message.
		v.hide()
	}
	return hr
}

func (v *trayWebView) resize(width, height int32) {
	if v == nil || v.closed || v.failed {
		return
	}
	v.width, v.height = width, height
	if v.controller != nil {
		v.fail(v.applyBounds())
	}
}

func (v *trayWebView) applyBounds() error {
	if v.width > 0 && v.height > 0 {
		// x64 passes a 16-byte by-value RECT as a pointer to a 16-byte
		// aligned caller-owned copy. The first two int32s are left/top.
		var storage [8]int32
		first := int((-uintptr(unsafe.Pointer(&storage[0])) & 15) / 4)
		storage[first+2], storage[first+3] = v.width, v.height
		if err := trayWVCheckHRESULT(trayWVCallPtr(v.controller, trayWVPutBounds, &storage[first]), "put_Bounds"); err != nil {
			return err
		}
	}
	return trayWVCheckHRESULT(trayWVCall(v.controller, trayWVNotifyMove), "NotifyParentWindowPositionChanged")
}

func (v *trayWebView) setVisible(visible bool) {
	if v == nil || v.closed || v.failed {
		return
	}
	v.wantsVisible = visible
	if v.controller != nil && (v.loaded || !visible) {
		var value uintptr
		if visible {
			value = 1
		}
		v.fail(trayWVCheckHRESULT(trayWVCallValue(v.controller, trayWVPutVisible, value), "put_IsVisible"))
	}
}

func (v *trayWebView) focus() {
	if v != nil && !v.closed && !v.failed && v.loaded && v.wantsVisible {
		v.fail(trayWVCheckHRESULT(trayWVCallValue(v.controller, trayWVMoveFocus, 0), "MoveFocus")) // MOVE_FOCUS_REASON_PROGRAMMATIC
	}
}

func (v *trayWebView) close() {
	if v == nil || v.closed {
		return
	}
	v.closed = true
	v.ready, v.hide, v.layout = nil, nil, nil
	v.pageURL, v.requestURL, v.sourceURL = "", "", ""
	for i := len(v.events) - 1; i >= 0; i-- {
		e := v.events[i]
		trayWVCallValue(e.target, e.remove, uintptr(e.token))
	}
	v.events = nil
	if v.controller != nil {
		trayWVCall(v.controller, trayWVClose)
	}
	if v.core != nil {
		trayWVCall(v.core, trayWVRelease)
		v.core = nil
	}
	if v.controller != nil {
		trayWVCall(v.controller, trayWVRelease)
		v.controller = nil
	}
	if v.environment != nil {
		trayWVCall(v.environment, trayWVRelease)
		v.environment = nil
	}
	// A pending completion may still Invoke. Its runtime-owned reference
	// keeps the handler pinned until Release; its closed view only discards
	// a late environment or closes a late controller, without notifying UI.
}
