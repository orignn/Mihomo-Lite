package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const tunNullDevice = `\\?\GLOBALROOT\Device\Null`

var (
	tunKernel32      = windows.NewLazySystemDLL("kernel32.dll")
	tunAllocConsole  = tunKernel32.NewProc("AllocConsole")
	tunFreeConsole   = tunKernel32.NewProc("FreeConsole")
	tunConsoleWindow = tunKernel32.NewProc("GetConsoleWindow")
	tunShowWindow    = windows.NewLazySystemDLL("user32.dll").NewProc("ShowWindow")
)

func acquireTunMutex() (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)")
	if err != nil {
		return 0, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	name, _ := windows.UTF16PtrFromString(`Global\MihomoLite-TUN-v1`)
	h, err := windows.CreateMutex(&sa, false, name)
	if err != nil && h != 0 {
		_ = windows.CloseHandle(h)
		h = 0
	}
	return h, err
}

func runTunOwnedCore(i *tunInstall, pipe, parent windows.Handle, adapter string, profile []byte) (code int) {
	return runTunOwnedCoreResources(i, pipe, parent, adapter, profile, nil)
}

func runTunOwnedCoreResources(i *tunInstall, pipe, parent windows.Handle, adapter string, profile []byte, resources []tunRuleResource) (code int) {
	var forceAttempted bool
	// Register first so this runs after stage and handle cleanup. The closure
	// reads the final stop result, not the value at defer registration time.
	defer func() { code = applyTunExitMetadata(code, forceAttempted) }()
	guard, err := acquireTunMutex()
	if err != nil {
		return tunExitConflict
	}
	defer windows.CloseHandle(guard)
	if exists, err := tunAdapterExists(adapter, 0, true); err != nil || exists {
		return tunExitConflict
	}
	if _, _, conflict, err := readTunInterfaces(adapter, true); err != nil || conflict {
		return tunExitConflict
	}
	if conflict, _, err := tunRouteState(0); err != nil || conflict {
		return tunExitConflict
	}
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		// No commands are accepted after the snapshot. A byte, EOF or I/O error
		// all request shutdown. The parent cannot inherit this handle by accident.
		var b [1]byte
		_, _ = (tunPipe{h: pipe, ctx: ctx}).Read(b[:])
	}()
	defer func() { cancel(); <-stop }()
	requested := func() bool {
		select {
		case <-stop:
			return true
		default:
		}
		status, err := windows.WaitForSingleObject(parent, 0)
		return err != nil || status != uint32(windows.WAIT_TIMEOUT)
	}
	if requested() {
		return 0
	}
	stage, err := privateTunStage(i, "session-"+adapter)
	if err != nil {
		return tunExitFailed
	}
	defer func() {
		if err := os.RemoveAll(stage); err != nil {
			code = tunStageCleanupExit(code)
		}
	}()
	// Resource names are generated identifiers, never subscriber paths. All
	// bytes and bindings were checked before the stage was created.
	for index, resource := range resources {
		if resource.ID != fmt.Sprintf("r%04d", index) {
			return tunExitProfile
		}
		f, err := os.OpenFile(filepath.Join(stage, resource.ID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return tunExitFailed
		}
		_, writeErr := f.Write(resource.Data)
		syncErr := f.Sync()
		closeErr := f.Close()
		if writeErr != nil || syncErr != nil || closeErr != nil {
			return tunExitFailed
		}
	}
	// CTRL_BREAK cannot target a CREATE_NO_WINDOW process. Allocate a private
	// console so neither the launcher nor the user's terminal receives it.
	_, _, _ = tunFreeConsole.Call()
	if result, _, _ := tunAllocConsole.Call(); result == 0 {
		return tunExitFailed
	}
	defer tunFreeConsole.Call()
	if hwnd, _, _ := tunConsoleWindow.Call(); hwnd != 0 {
		_, _, _ = tunShowWindow.Call(hwnd, 0)
	}
	if requested() {
		return 0
	}
	gateway, err := newTunPanelGateway()
	if err != nil {
		return tunExitFailed
	}
	defer gateway.Close()
	profile, err = gateway.configure(profile)
	if err != nil {
		return tunExitProfile
	}
	job, process, write, err := launchTunCore(i, stage)
	if err != nil {
		return tunExitFailed
	}
	gateway.corePID.Store(process.ProcessId)
	defer windows.CloseHandle(process.Process)
	defer windows.CloseHandle(job)
	inputDone := make(chan error, 1)
	go func() {
		f := os.NewFile(uintptr(write), "TUN config stdin")
		_, err := f.Write(profile)
		_ = f.Close()
		inputDone <- err
	}()
	var luid uint64
	var guid string
	var ready bool
	startedAt := time.Now()
	startup := startedAt.Add(33 * time.Second)
	nextCheck := time.Time{}
	for {
		if requested() {
			code = 0
			break
		}
		state, err := windows.WaitForSingleObject(process.Process, tunReadyWaitMillis(ready))
		if err != nil || state == windows.WAIT_OBJECT_0 {
			code = tunExitCore
			break
		}
		select {
		case err := <-inputDone:
			if err != nil {
				code = tunExitCore
			}
		default:
		}
		if code != 0 {
			break
		}
		if !ready && time.Now().After(startup) {
			code = tunExitNotReady
			break
		}
		if time.Now().Before(nextCheck) {
			continue
		}
		index, address, found, err := readTunInterfaces(adapter, false)
		if luid == 0 {
			luid = index
		}
		installed := false
		if err == nil && found && address && index != 0 && index == luid {
			_, installed, err = tunRouteState(luid)
		}
		if !ready && installed && err == nil && gateway.ready(ctx) {
			msg := encodeTunReady(process.ProcessId, luid)
			panelMsg := encodeTunPanelFrame(gateway.port, gateway.secret)
			replyCtx, replyCancel := context.WithTimeout(ctx, 2*time.Second)
			reply := tunPipe{h: pipe, ctx: replyCtx}
			_, err = reply.Write(panelMsg[:])
			if err == nil {
				_, err = reply.Write(msg[:])
			}
			replyCancel()
			if err != nil {
				code = tunExitFailed
				break
			}
			if guid == "" && luid != 0 {
				guid, _ = findTunAdapterExactGUID(tunSessionIdentity{adapter: adapter, luid: luid})
			}
			ready = true
		} else if ready && (!installed || err != nil) {
			code = tunExitCore
			break
		}
		nextCheck = time.Now().Add(tunReadyCheckInterval(ready, time.Since(startedAt)))
	}
	if luid == 0 {
		luid, _, _, _ = readTunInterfaces(adapter, false)
	}
	if luid == 0 {
		if match, err := findTunAdapter(tunSessionIdentity{adapter: adapter}, false); err == nil && match.luid != 0 {
			luid = match.luid
		}
	}
	if guid == "" && luid != 0 {
		guid, _ = findTunAdapterExactGUID(tunSessionIdentity{adapter: adapter, luid: luid})
	}
	if ready {
		_ = gateway.closeConnections(context.Background())
		_ = gateway.disableTun(context.Background())
	}
	_ = gateway.Close()
	exited, forced := stopTunJob(job, process.Process, process.ProcessId)
	forceAttempted = forced
	if !exited {
		return tunCleanupCore.exitCode()
	}
	identity := tunSessionIdentity{adapter: adapter, luid: luid, guid: guid}
	var removeAdapter func()
	if identity.valid() {
		removeAdapter = func() { _, _ = removeOwnedTunAdapter(identity) }
	}
	status := waitTunNetworkCleanupWithFallback(
		func() tunCleanupStatus { return probeTunSessionNetwork(identity).status },
		removeAdapter,
		time.Now,
		time.Sleep,
	)
	if status != 0 {
		return status.exitCode()
	}
	if forced && code == 0 {
		return tunExitForced
	}
	return code
}

func launchTunCore(i *tunInstall, stage string) (windows.Handle, windows.ProcessInformation, windows.Handle, error) {
	var process windows.ProcessInformation
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, process, 0, err
	}
	success := false
	defer func() {
		if !success {
			_ = windows.CloseHandle(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return 0, process, 0, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var read, write windows.Handle
	if err := windows.CreatePipe(&read, &write, &sa, 0); err != nil {
		return 0, process, 0, err
	}
	defer windows.CloseHandle(read)
	defer func() {
		if !success {
			_ = windows.CloseHandle(write)
		}
	}()
	if err := windows.SetHandleInformation(write, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return 0, process, 0, err
	}
	nulName, _ := windows.UTF16PtrFromString(tunNullDevice)
	nul, err := windows.CreateFile(nulName, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, &sa, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0, process, 0, err
	}
	defer windows.CloseHandle(nul)
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return 0, process, 0, err
	}
	defer attrs.Delete()
	if err := attrs.Update(0x0002000d, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return 0, process, 0, err
	} // PROC_THREAD_ATTRIBUTE_JOB_LIST
	handles := [2]windows.Handle{read, nul}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return 0, process, 0, err
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return 0, process, 0, err
	}
	win, err := windows.GetWindowsDirectory()
	if err != nil {
		return 0, process, 0, err
	}
	// CreateProcessW requires a sorted Unicode block with two final NULs. No
	// PATH from the parent, loader search directory, or Mihomo hooks survive.
	var env []uint16
	for _, value := range []string{"APPDATA=" + stage, "LOCALAPPDATA=" + stage, "PATH=" + sys, "SystemDrive=" + filepath.VolumeName(win), "SystemRoot=" + win, "TEMP=" + stage, "TMP=" + stage, "USERPROFILE=" + stage, "WINDIR=" + win} {
		item, e := windows.UTF16FromString(value)
		if e != nil {
			return 0, process, 0, e
		}
		env = append(env, item...)
	}
	env = append(env, 0)
	exe, err := windows.UTF16PtrFromString(i.core)
	if err != nil {
		return 0, process, 0, err
	}
	command, err := windows.UTF16PtrFromString(windows.EscapeArg(i.core) + " -d " + windows.EscapeArg(stage) + " -f -")
	if err != nil {
		return 0, process, 0, err
	}
	cwd, err := windows.UTF16PtrFromString(stage)
	if err != nil {
		return 0, process, 0, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = read, nul, nul
	err = windows.CreateProcess(exe, command, nil, nil, true, windows.CREATE_NEW_PROCESS_GROUP|windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &env[0], cwd, &si.StartupInfo, &process)
	runtime.KeepAlive(handles)
	runtime.KeepAlive(job)
	if err != nil {
		return 0, process, 0, err
	}
	_ = windows.CloseHandle(process.Thread)
	success = true
	return job, process, write, nil
}

func tunReadyWaitMillis(ready bool) uint32 {
	if !ready {
		return 50
	}
	return 100
}

func tunReadyCheckInterval(ready bool, elapsed time.Duration) time.Duration {
	if ready {
		return 350 * time.Millisecond
	}
	switch {
	case elapsed < 2*time.Second:
		return 50 * time.Millisecond
	case elapsed < 6*time.Second:
		return 150 * time.Millisecond
	default:
		return 350 * time.Millisecond
	}
}

func stopTunJob(job, core windows.Handle, pid uint32) (exited, forced bool) {
	state, err := windows.WaitForSingleObject(core, 0)
	if err == nil && state == windows.WAIT_OBJECT_0 {
		return true, false
	}
	if windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, pid) == nil {
		if state, err = windows.WaitForSingleObject(core, tunGracefulStopMillis); err == nil && state == windows.WAIT_OBJECT_0 {
			return true, false
		}
	}
	if windows.TerminateJobObject(job, 1) != nil {
		return false, true
	}
	state, err = windows.WaitForSingleObject(core, tunForcedStopMillis)
	return err == nil && state == windows.WAIT_OBJECT_0, true
}
