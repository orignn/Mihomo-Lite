package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	tunExitFailed        = 1
	tunExitProfile       = 2
	tunExitConflict      = 3
	tunExitNotReady      = 4
	tunExitCore          = 5
	tunExitTrust         = 7
	tunExitForced        = 8
	tunReady             = 0xa1
	tunReadySize         = 13
	tunNativeStartupWait = 90 * time.Second
)

func encodeTunReady(pid uint32, luid uint64) (frame [tunReadySize]byte) {
	frame[0] = tunReady
	binary.LittleEndian.PutUint32(frame[1:5], pid)
	binary.LittleEndian.PutUint64(frame[5:], luid)
	return frame
}

func decodeTunReady(frame [tunReadySize]byte) (pid uint32, luid uint64, ok bool) {
	pid = binary.LittleEndian.Uint32(frame[1:5])
	luid = binary.LittleEndian.Uint64(frame[5:])
	return pid, luid, frame[0] == tunReady && pid != 0 && luid != 0
}

type tunShellExecuteInfo struct {
	size, mask                        uint32
	hwnd                              windows.Handle
	verb, file, parameters, directory *uint16
	show                              int32
	instance, idList                  windows.Handle
	class                             *uint16
	classKey                          windows.Handle
	hotKey                            uint32
	icon, process                     windows.Handle
}

var tunUACPending atomic.Bool

func elevateTunHelper(i *tunInstall, id string) (windows.Handle, error) {
	call := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(i.helper)
	args, _ := windows.UTF16PtrFromString("--tun-helper " + id + " " + strconv.Itoa(os.Getpid()))
	dir, _ := windows.UTF16PtrFromString(i.dir)
	info := tunShellExecuteInfo{mask: 0x40 | 0x100 | 0x400, verb: verb, file: file, parameters: args, directory: dir, show: 0}
	info.size = uint32(unsafe.Sizeof(info))
	result, _, err := call.Call(uintptr(unsafe.Pointer(&info)))
	if result == 0 {
		return 0, err
	}
	if info.process == 0 {
		return 0, errTunInstall
	}
	return info.process, nil
}

func checkTunLauncherPrivilege() error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("请用普通权限运行主程序，再点击连接并确认 TUN 的 UAC 提示")
	}
	return nil
}

type tunCleanupIdentityError struct {
	err      error
	identity tunSessionIdentity
}

func (e tunCleanupIdentityError) Error() string { return e.err.Error() }
func (e tunCleanupIdentityError) Unwrap() error { return e.err }

func startNativeTun(ctx context.Context, _ string, adapter string, config []byte) (*tunProcess, error) {
	if err := checkTunLauncherPrivilege(); err != nil {
		return nil, err
	}
	id := strings.TrimPrefix(adapter, tunAdapterPrefix)
	if adapter != tunAdapterPrefix+id || !validTunSessionID(id) || len(config) < 1 || len(config) > tunMaxConfig {
		return nil, errors.New("TUN 会话参数无效")
	}
	if ctx.Err() != nil {
		return nil, errConnectionCancelled
	}
	i, err := openTunInstall()
	if err != nil {
		return nil, err
	}
	owner := true
	defer func() {
		if owner {
			i.close()
		}
	}()
	self, err := os.Executable()
	if err != nil {
		return nil, errTunInstall
	}
	selfHash, err := tunFileDigest(self)
	if err != nil {
		return nil, errTunInstall
	}
	helperHash, err := tunFileDigest(i.helper)
	if err != nil || helperHash != selfHash || i.checkCore() != nil {
		return nil, errTunInstall
	}
	pipe, err := createTunPipe(id)
	if err != nil {
		return nil, errors.New("无法创建本机 TUN 控制管道")
	}
	keepPipe := false
	defer func() {
		if !keepPipe {
			_ = windows.CloseHandle(pipe)
		}
	}()
	type launched struct {
		process windows.Handle
		err     error
	}
	if !tunUACPending.CompareAndSwap(false, true) {
		return nil, errors.New("上一个 TUN 管理员确认尚未关闭，请先处理该提示")
	}
	launch := make(chan launched)
	owner = false
	// The UAC prompt can outlive a canceled connection. Keep the verified
	// directory/EXE pinned until the Windows shell is done; an orphaned prompt
	// cannot start a core because its session pipe has gone away.
	go func() {
		defer i.close()
		h, err := elevateTunHelper(i, id)
		tunUACPending.Store(false)
		select {
		case launch <- launched{h, err}:
		case <-ctx.Done():
			if h != 0 {
				_ = windows.CloseHandle(h)
			}
		}
	}()
	var h windows.Handle
	select {
	case <-ctx.Done():
		return nil, errConnectionCancelled
	case result := <-launch:
		if errors.Is(result.err, windows.ERROR_CANCELLED) {
			return nil, errors.New("已取消 TUN 的管理员确认；未开启 TUN")
		}
		if result.err != nil {
			return nil, errors.New("无法启动 TUN 管理员辅助程序")
		}
		h = result.process
	}
	expected, err := windows.GetProcessId(h)
	if err != nil {
		_ = windows.CloseHandle(h)
		return nil, tunExitError(tunExitTrust)
	}
	done := make(chan struct{})
	var finalErr error
	go func() {
		defer close(done)
		defer windows.CloseHandle(h)
		if s, err := windows.WaitForSingleObject(h, windows.INFINITE); err != nil || s != windows.WAIT_OBJECT_0 {
			finalErr = tunCleanupError("无法确认 TUN 辅助程序进程已退出")
			return
		}
		var code uint32
		if windows.GetExitCodeProcess(h, &code) != nil {
			finalErr = tunCleanupError("无法读取 TUN 辅助程序的退出结果")
			return
		}
		finalErr = tunExitError(code)
	}()
	// Large verified MRS snapshots can exceed the old 40-second budget. The
	// ordinary side must not time out while the elevated helper is still checking
	// or writing resources; ready remains bounded by the helper's core startup.
	startup, cancel := context.WithTimeout(ctx, tunNativeStartupWait)
	defer cancel()
	p := tunPipe{h: pipe, ctx: startup}
	go func() {
		select {
		case <-done:
			cancel()
		case <-startup.Done():
		}
	}()
	fail := func(fallback error) (*tunProcess, error) {
		keepPipe = true
		_ = windows.CloseHandle(pipe)
		select {
		case <-done:
			if errors.Is(finalErr, errTunCleanup) {
				return nil, finalErr
			}
			if ctx.Err() != nil {
				return nil, errConnectionCancelled
			}
			if finalErr != nil {
				return nil, finalErr
			}
			return nil, fallback
		case <-time.After(tunHelperCleanupWait):
			return nil, tunCleanupError("在等待期限内未收到 TUN 辅助程序的清理结果")
		}
	}
	if p.connect() != nil {
		return fail(tunExitError(tunExitFailed))
	}
	var client uint32
	if windows.GetNamedPipeClientProcessId(pipe, &client) != nil || client != expected {
		return fail(tunExitError(tunExitTrust))
	}
	var header [4]byte
	binary.LittleEndian.PutUint32(header[:], uint32(len(config)))
	if _, err = p.Write(header[:]); err != nil {
		return fail(tunExitError(tunExitFailed))
	}
	if _, err = p.Write(config); err != nil {
		return fail(tunExitError(tunExitFailed))
	}
	var panelFrame [tunPanelFrameSize]byte
	if _, err = io.ReadFull(p, panelFrame[:]); err != nil {
		return fail(tunExitError(tunExitNotReady))
	}
	panelPort, panelSecret, validPanel := decodeTunPanelFrame(panelFrame)
	if !validPanel {
		return fail(tunExitError(tunExitNotReady))
	}
	var ready [tunReadySize]byte
	if _, err = io.ReadFull(p, ready[:]); err != nil {
		return fail(tunExitError(tunExitNotReady))
	}
	pid, luid, ok := decodeTunReady(ready)
	if !ok || ctx.Err() != nil {
		proc, err := fail(tunExitError(tunExitFailed))
		if ok && luid != 0 && err != nil && errors.Is(err, errTunCleanup) {
			guid, _ := findTunAdapterExactGUID(tunSessionIdentity{adapter: adapter, luid: luid})
			err = tunCleanupIdentityError{err: err, identity: tunSessionIdentity{adapter: adapter, luid: luid, guid: guid}}
		}
		return proc, err
	}
	sessionDone := make(chan struct{})
	stop := make(chan struct{}, 1)
	go func() {
		select {
		case <-stop:
			_ = windows.CloseHandle(pipe)
			<-done
		case <-done:
			_ = windows.CloseHandle(pipe)
		}
		close(sessionDone)
	}()
	keepPipe = true
	guid, _ := findTunAdapterExactGUID(tunSessionIdentity{adapter: adapter, luid: luid})
	return &tunProcess{pid: int(pid), panelPort: panelPort, panelSecret: panelSecret, identity: tunSessionIdentity{adapter: adapter, luid: luid, guid: guid}, done: sessionDone, stop: func() {
		select {
		case stop <- struct{}{}:
		default:
		}
	}, result: func() error { return finalErr }}, nil
}

func tunExitError(code uint32) error {
	base := code &^ uint32(tunExitForceAttempted)
	result, recognized := tunBaseExitError(base)
	if !recognized {
		return tunCleanupError("TUN 辅助程序未返回可识别的退出结果")
	}
	if code&tunExitForceAttempted != 0 {
		// A clean base result remains clean for the cleanup guard, but a stop
		// attempt is still visible as the existing non-graceful-stop diagnostic.
		if result == nil {
			result, _ = tunBaseExitError(tunExitForced)
		}
		return tunExitMetadataOutcome{cause: result, forceAttempted: true}
	}
	return result
}

func tunBaseExitError(code uint32) (error, bool) {
	if cleanup := tunCleanupFromExit(code); cleanup != 0 {
		return tunCleanupOutcome{status: cleanup}, true
	}
	switch code {
	case 0:
		return nil, true
	case tunExitProfile:
		return errors.New("管理员侧拒绝了不兼容的 TUN 配置"), true
	case tunExitConflict:
		return errors.New("发现其他 Mihomo Lite TUN 或同网段适配器，未更改路由"), true
	case tunExitNotReady:
		return errors.New("未确认 TUN 适配器和 IPv4 路由已就绪"), true
	case tunExitCore:
		return errors.New("TUN 内核意外退出，或适配器和路由已失效；不会自动重连"), true
	case tunExitTrust:
		return errors.New("TUN 辅助程序路径或会话身份未通过验证"), true
	case tunExitForced:
		return errors.New("TUN 内核未能正常退出；专属适配器及路由已确认清理"), true
	case tunExitFailed:
		return errors.New("TUN 辅助程序未能启动会话"), true
	default:
		return nil, false
	}
}

func runTunHelper(args []string) int {
	id, parentID, ok := parseTunHelperArgs(args)
	if !ok || !windows.GetCurrentProcessToken().IsElevated() {
		return tunExitTrust
	}
	if windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32) != nil {
		return tunExitTrust
	}
	i, err := openTunInstall()
	if err != nil {
		return tunExitTrust
	}
	defer i.close()
	self, err := os.Executable()
	if err != nil || !strings.EqualFold(filepath.Clean(self), i.helper) || i.checkCore() != nil {
		return tunExitTrust
	}
	pipe, err := openTunPipe(id)
	if err != nil {
		return tunExitTrust
	}
	defer windows.CloseHandle(pipe)
	parent, err := authenticateTunParent(pipe, parentID)
	if err != nil {
		return tunExitTrust
	}
	defer windows.CloseHandle(parent)
	ctx, cancel := context.WithTimeout(context.Background(), tunNativeStartupWait)
	var header [4]byte
	p := tunPipe{h: pipe, ctx: ctx}
	_, err = io.ReadFull(p, header[:])
	length := binary.LittleEndian.Uint32(header[:])
	if err != nil || length == 0 || length > tunMaxConfig {
		cancel()
		return tunExitProfile
	}
	raw := make([]byte, length)
	_, err = io.ReadFull(p, raw)
	cancel()
	if err != nil {
		return tunExitProfile
	}
	adapter := tunAdapterPrefix + id
	config, resources, err := unpackTunResourceBundle(raw)
	if err != nil {
		return tunExitProfile
	}
	rendered, err := renderTunProfileResources(config, adapter, resources)
	if err != nil {
		return tunExitProfile
	}
	return runTunOwnedCoreResources(i, pipe, parent, adapter, rendered, resources)
}
