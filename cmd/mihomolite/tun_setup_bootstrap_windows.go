package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

const tunBootstrapVerb = "--tun-bootstrap-setup"

const (
	tunBootstrapFailed  = 1
	tunBootstrapBusy    = 2
	tunBootstrapPending = 3
	tunBootstrapChanged = 4
)

var errTunBootstrap = errors.New("无法准备受保护的 TUN 安装器；请检查安装目录或占用")
var errTunSetupBusy = errors.New("已有 TUN 会话、安装或清理操作；请完成后再试")
var errTunSetupChanged = errors.New("受保护的 TUN 安装器不匹配、已变化或无法安全验证；拒绝覆盖")

func bootstrapProtectedTunSetup(ctx context.Context, self *os.File, programFiles string, release tunReleaseManifest) error {
	code, err := runElevatedTunSetup(ctx, self.Name(), tunBootstrapVerb+" "+release.digest, programFiles, errTunBootstrap)
	if err != nil {
		return err
	}
	switch code {
	case 0:
		return nil
	case tunBootstrapBusy:
		return errTunSetupBusy
	case tunBootstrapPending:
		return errTunInstallPending
	case tunBootstrapChanged:
		return errTunSetupChanged
	default:
		return errTunBootstrap
	}
}

// A native, narrowly scoped entrypoint before launcher state is opened. Reopen
// and authenticate the authorized Ed25519 bundle, and copy only its setup executable.
// No caller-selected filesystem paths, profile, PowerShell or other child process.
func runTunSetupBootstrap(args []string) int {
	if windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32) != nil {
		return tunBootstrapFailed
	}
	if len(args) != 1 || !tunReleaseDigestPattern.MatchString(args[0]) || !windows.GetCurrentProcessToken().IsElevated() {
		return tunBootstrapFailed
	}
	in, err := loadTunRepairRelease()
	if err != nil {
		return tunBootstrapChanged
	}
	defer in.close()
	if in.release.digest != args[0] {
		return tunBootstrapChanged
	}
	root, err := openProtectedTunFiles("")
	if err != nil {
		return tunBootstrapFailed
	}
	defer root.close()
	guard, err := acquireTunMutex()
	if err != nil {
		return tunBootstrapBusy
	}
	defer windows.CloseHandle(guard)
	previous, err := inspectTunRepairDestination(root.dir, in.key, in.release)
	if errors.Is(err, errTunInstallPending) {
		return tunBootstrapPending
	}
	if err != nil {
		return tunBootstrapChanged
	}
	setup := in.release.file(tunSetupExe)
	if previous != setup.SHA256 && writeProtectedTunSetup(root.dir, in.input.dir, previous != "", setup) != nil {
		return tunBootstrapFailed
	}
	if h, e := currentTunSetupSHA(root.dir); e != nil || h != setup.SHA256 {
		return tunBootstrapChanged
	}
	return 0
}

const tunSetupReadSDDL = "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;GRGX;;;BU)"

func writeProtectedTunSetup(programFiles, bundle string, replace bool, meta tunReleaseFile) error {
	dir := filepath.Join(programFiles, tunSetupDir)
	if exists, err := tunPathExists(dir); err != nil {
		return errTunBootstrap
	} else if !exists {
		sd, err := windows.SecurityDescriptorFromString(tunSetupReadSDDL)
		if err != nil {
			return errTunBootstrap
		}
		p, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return errTunBootstrap
		}
		sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
		if windows.CreateDirectory(p, &sa) != nil {
			return errTunBootstrap
		}
	}
	guard, err := pinTunDirectory(dir, true)
	if err != nil {
		return errTunBootstrap
	}
	defer guard.close()
	from, err := readPinnedTunObject(filepath.Join(bundle, tunSetupExe), false)
	if err != nil {
		return errTunBootstrap
	}
	defer from.Close()
	var nonce [12]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return errTunBootstrap
	}
	stage := filepath.Join(dir, ".bootstrap-"+hex.EncodeToString(nonce[:])+".tmp")
	stageName, err := windows.UTF16PtrFromString(stage)
	if err != nil {
		return errTunBootstrap
	}
	end, err := windows.UTF16PtrFromString(filepath.Join(dir, tunSetupExe))
	if err != nil {
		return errTunBootstrap
	}
	sd, err := windows.SecurityDescriptorFromString("O:BAG:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGX;;;BU)")
	if err != nil {
		return errTunBootstrap
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	h, err := windows.CreateFile(stageName, windows.GENERIC_WRITE, 0, &sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return errTunBootstrap
	}
	out := os.NewFile(uintptr(h), stage)
	// Remove only the fresh temporary file before attempting publication. After
	// an uncertain move, preserve any remaining stage for an administrator.
	moved := false
	defer func() {
		if !moved {
			_ = os.Remove(stage)
		}
	}()
	_, copyErr := io.Copy(out, io.LimitReader(from, meta.Size+1))
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		return errTunBootstrap
	}
	staged, err := readPinnedTunObject(stage, true)
	if err != nil {
		return errTunBootstrap
	}
	err = verifyTunReleasePayload(staged, meta)
	staged.Close()
	if err != nil {
		return errTunBootstrap
	}
	flags := uint32(windows.MOVEFILE_WRITE_THROUGH)
	if replace {
		flags |= windows.MOVEFILE_REPLACE_EXISTING
	}
	moved = true
	if windows.MoveFileEx(stageName, end, flags) != nil {
		return errTunBootstrap
	}
	return nil
}

// Keep the reservation and all filesystem pins through native settlement, even
// if HTTP disconnects. Never kill an approved privileged transaction.
func runElevatedTunSetup(ctx context.Context, executable, args, dir string, failure error) (uint32, error) {
	if ctx.Err() != nil {
		return 0, errTunSetupCancelled
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, er1 := windows.UTF16PtrFromString(executable)
	parameters, er2 := windows.UTF16PtrFromString(args)
	directory, er3 := windows.UTF16PtrFromString(dir)
	if er1 != nil || er2 != nil || er3 != nil {
		return 0, failure
	}
	info := tunShellExecuteInfo{mask: 0x40 | 0x100 | 0x400, verb: verb, file: file, parameters: parameters, directory: directory, show: 0}
	info.size = uint32(unsafe.Sizeof(info))
	r, _, e := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	if r == 0 {
		if errors.Is(e, windows.ERROR_CANCELLED) {
			return 0, errTunSetupCancelled
		}
		return 0, failure
	}
	if info.process == 0 {
		return 0, failure
	}
	defer windows.CloseHandle(info.process)
	if s, w := windows.WaitForSingleObject(info.process, windows.INFINITE); w != nil || s != windows.WAIT_OBJECT_0 {
		return 0, failure
	}
	var code uint32
	if windows.GetExitCodeProcess(info.process, &code) != nil {
		return 0, failure
	}
	return code, nil
}
