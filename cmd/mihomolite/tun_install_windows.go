package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	tunInstallDir  = "MihomoLite-TUN"
	tunHelperName  = "MihomoLite.exe"
	tunCoreSHA256  = "5a0231811a80b27477ebdee15684b41946d01afbd2114534e9a4b256125ca147"
	tunPrivateSDDL = "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
)

var errTunInstall = errors.New("未找到匹配的受保护 TUN 组件，请先点「安装／修复 TUN 组件」")
var errTunInstallPending = errors.New("TUN 安装事务尚未完成，请由管理员核对并恢复；拒绝覆盖")

type tunInstall struct {
	dir, helper, core string
	pins              []windows.Handle
}

func (i *tunInstall) close() {
	for n := len(i.pins) - 1; n >= 0; n-- {
		_ = windows.CloseHandle(i.pins[n])
	}
}

func openTunInstall() (*tunInstall, error) {
	i, err := openProtectedTunFiles(tunInstallDir)
	if err != nil {
		return nil, err
	}
	if err = checkTunInstallJournal(i.dir); err != nil {
		i.close()
		return nil, err
	}
	for _, path := range []string{i.helper, i.core} {
		h, err := openTunObject(path, false, true, false)
		if err != nil {
			i.close()
			return nil, errTunInstall
		}
		i.pins = append(i.pins, h)
	}
	return i, nil
}

func checkTunInstallJournal(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, "tun-install-pending.json")); !os.IsNotExist(err) {
		return errTunInstallPending
	}
	return nil
}

func openProtectedTunFiles(directory string, names ...string) (_ *tunInstall, outErr error) {
	if directory != tunInstallDir && directory != tunSetupDir && (directory != "" || len(names) != 0) {
		return nil, errTunInstall
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT_PATH)
	if err != nil {
		return nil, errTunInstall
	}
	dir := filepath.Join(programFiles, directory)
	i, err := pinTunDirectory(dir, true)
	if err != nil {
		return nil, errTunInstall
	}
	i.helper, i.core = filepath.Join(dir, tunHelperName), filepath.Join(dir, coreExecutable)
	defer func() {
		if outErr != nil {
			i.close()
		}
	}()
	for _, name := range names {
		if name != tunHelperName && name != coreExecutable && name != tunSetupExe {
			return nil, errTunInstall
		}
		h, err := openTunObject(filepath.Join(dir, name), false, true, false)
		if err != nil {
			return nil, errTunInstall
		}
		i.pins = append(i.pins, h)
	}
	return i, nil
}

func openTunObject(path string, folder, trusted, root bool) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, errTunInstall
	}
	access, share := uint32(windows.GENERIC_READ), uint32(windows.FILE_SHARE_READ)
	if folder {
		access, share = windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE
	}
	h, err := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != folder || !folder && info.NumberOfLinks != 1 || trusted && !trustedTunACL(h, root) {
		windows.CloseHandle(h)
		return 0, errTunInstall
	}
	return h, nil
}

func pinTunDirectory(dir string, trusted bool) (_ *tunInstall, outErr error) {
	volume := filepath.VolumeName(dir)
	if len(volume) != 2 || volume[1] != ':' || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errTunInstall
	}
	root := volume + `\`
	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil || windows.GetDriveType(rootPtr) != windows.DRIVE_FIXED {
		return nil, errTunInstall
	}
	i := &tunInstall{dir: dir}
	defer func() {
		if outErr != nil {
			i.close()
		}
	}()
	h, err := openTunObject(root, true, trusted, true)
	if err != nil {
		return nil, err
	}
	i.pins = append(i.pins, h)
	if dir == root {
		return i, nil
	}
	path := root
	for _, part := range strings.Split(strings.TrimPrefix(dir, root), `\`) {
		if part == "" || strings.TrimRight(part, " .") != part || strings.ContainsAny(part, ":/") {
			return nil, errTunInstall
		}
		path = filepath.Join(path, part)
		h, err := openTunObject(path, true, trusted, false)
		if err != nil {
			return nil, err
		}
		i.pins = append(i.pins, h)
	}
	return i, nil
}

func readPinnedTunObject(path string, trusted bool) (*os.File, error) {
	h, err := openTunObject(path, false, trusted, false)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func trustedTunOwner(sid *windows.SID) bool {
	if sid == nil {
		return false
	}
	switch sid.String() {
	case "S-1-5-18", "S-1-5-32-544", "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464":
		return true // SYSTEM, Administrators, TrustedInstaller.
	}
	return false
}

func trustedTunACL(handle windows.Handle, root bool) bool {
	sd, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || !trustedTunOwner(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	// DELETE_CHILD on a parent can bypass a child's deletion ACL. Only at
	// the volume root, creating unrelated children is allowed; it cannot replace
	// the pinned Program Files entry. Everything below that root is restrictive.
	mutation := uint32(windows.GENERIC_ALL | windows.WRITE_DAC | windows.WRITE_OWNER | 0x40)
	if !root {
		mutation |= windows.GENERIC_WRITE | windows.DELETE | 0x116
	}
	for idx := uint32(0); idx < uint32(acl.AceCount); idx++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, idx, &ace) != nil || ace == nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		switch ace.Header.AceType {
		case 0: // ACCESS_ALLOWED_ACE_TYPE (all other allow forms fail closed).
			if uint32(ace.Mask)&mutation != 0 && !trustedTunOwner((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
				return false
			}
		case 1: // ACCESS_DENIED_ACE_TYPE.
		default:
			return false
		}
	}
	return true
}

func tunFileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 95<<20 {
		return "", errTunInstall
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, 95<<20+1))
	if err != nil || n != info.Size() {
		return "", errTunInstall
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (i *tunInstall) checkCore() error {
	digest, err := tunFileDigest(i.core)
	if err != nil || digest != tunCoreSHA256 {
		return errTunInstall
	}
	return nil
}

func privateTunStage(i *tunInstall, name string) (string, error) {
	sd, err := windows.SecurityDescriptorFromString(tunPrivateSDDL)
	if err != nil {
		return "", err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	path := filepath.Join(i.dir, name)
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	if err := windows.CreateDirectory(ptr, &sa); err != nil {
		return "", err
	}
	return path, nil
}
