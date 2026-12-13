package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

var errAdmin = errors.New("部署必须经 Windows 管理员确认；未写入安装目录。")

func readPinnedBundle(f *os.File) (*bundle, error) {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errInputPath
	}
	return readBundle(f, st.Size())
}

func writeMember(b *bundle, path, sddl string, want payload) error {
	f, err := newSecureFile(path, sddl)
	if err != nil {
		return err
	}
	err = b.copyMember(f, want)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	verified, err := verifyInstalledFile(path, want)
	if err == nil {
		verified.Close()
	}
	return err
}

func verifyInstalledFile(path string, want payload) (*os.File, error) {
	f, err := pinFile(path, true)
	if err != nil {
		return nil, errDirectory
	}
	if err = checkBytes(io.Discard, f, want); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func installFresh(inputZIP string) (scratchRetained bool, err error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return false, errAdmin
	}
	var source dirPins
	defer source.close()
	f, err := pinInput(&source, inputZIP)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b, err := readPinnedBundle(f)
	if err != nil {
		return false, err
	}
	d, err := openDestination()
	if err != nil {
		return false, err
	}
	defer d.locks.close()
	if err = d.checkFresh(); err != nil {
		return false, err
	}

	// Resolve system paths and generate the staging name before any write.
	winDir, err := windows.GetWindowsDirectory()
	if err != nil {
		return false, errDirectory
	}
	systemDir, err := windows.GetSystemDirectory()
	if err != nil {
		return false, errDirectory
	}
	var nonce [12]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return false, errors.New("无法创建独立暂存名称；未继续部署。")
	}
	if err = newSecureDir(d.setup, protectedDir); err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return false, errExisting
		}
		return false, errDirectory
	}

	// No existing protected directory, installer or installed release is ever
	// overwritten. On failure leave newly created evidence in place.
	if d.locks.add(d.setup, true, false) != nil {
		return true, errDirectory
	}
	stage := filepath.Join(d.setup, "handoff-"+hex.EncodeToString(nonce[:]))
	var stagePins dirPins
	defer stagePins.close()
	if newSecureDir(stage, privateDir) != nil || stagePins.add(stage, true, false) != nil {
		return true, errors.New("无法创建只允许管理员访问的暂存目录。")
	}
	for _, want := range approvedFiles {
		if writeMember(b, filepath.Join(stage, want.name), privateFile, want) != nil {
			return true, errors.New("暂存组件写入或回读核验失败。")
		}
	}
	if err = requireAbsent(d.runtime); err != nil {
		return true, err
	}
	if err = assertIdle(); err != nil {
		return true, err
	}

	// Make the fixed installer path visible only after a successful write and
	// readback. Same-directory MoveFileEx does not replace an existing file.
	setup := filepath.Join(d.setup, setupExe)
	stagedSetup := filepath.Join(d.setup, ".setup-"+hex.EncodeToString(nonce[:])+".tmp")
	if writeMember(b, stagedSetup, protectedFile, approvedFiles[0]) != nil {
		return true, errors.New("专用安装器未能通过写入或回读核验。")
	}
	from, _ := windows.UTF16PtrFromString(stagedSetup)
	to, _ := windows.UTF16PtrFromString(setup)
	if windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH) != nil {
		return true, errors.New("无法安全提交专用安装器；不会覆盖目标。")
	}
	installed, err := verifyInstalledFile(setup, approvedFiles[0])
	if err != nil {
		return true, err
	}
	defer installed.Close()

	// The same protected installer used by the app performs independent
	// Ed25519, installed-self and payload verification and writes the four
	// runtime objects transactionally. No shell, core, action on a user
	// configuration, or invocation from the untrusted selected ZIP location.
	c := exec.Command(setup, "-install-bundle", stage)
	c.Dir = d.setup
	c.Env = []string{"SystemRoot=" + winDir, "WINDIR=" + winDir, "PATH=" + systemDir}
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err = c.Run(); err != nil {
		return true, fmt.Errorf("受保护安装器未报告成功。请保持断开并核对安装状态（%v）。", err)
	}
	if d.locks.add(d.runtime, true, false) != nil || requireAbsent(filepath.Join(d.runtime, pendingName)) != nil {
		return true, errors.New("组件落盘后无法确认目录安全或仍有待恢复事务；不报告成功。")
	}
	for _, want := range approvedFiles[1:] {
		verified, err := verifyInstalledFile(filepath.Join(d.runtime, want.name), want)
		if err != nil {
			return true, errors.New("安装后的四项运行文件未能全部通过权限及摘要复核。")
		}
		verified.Close()
	}

	// Only clean the five files created in this transaction after readback.
	// Leave unknown/locked files (and the directory) alone.
	for _, want := range approvedFiles {
		if os.Remove(filepath.Join(stage, want.name)) != nil {
			return true, nil
		}
	}
	stagePins.close()
	return os.Remove(stage) != nil, nil
}
