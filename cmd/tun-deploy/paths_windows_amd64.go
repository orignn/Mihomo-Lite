package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	setupDirName   = "MihomoLite-TUN-Setup"
	runtimeDirName = "MihomoLite-TUN"
	pendingName    = "tun-install-pending.json"
	protectedDir   = "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;GRGX;;;BU)"
	privateDir     = "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	protectedFile  = "O:BAG:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGX;;;BU)"
	privateFile    = "O:BAG:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"
)

var (
	errInputPath = errors.New("无法安全读取文件。请选择本地固定磁盘上的普通文件（非网络盘、U 盘或链接），并关闭写入它的程序。")
	errDirectory = errors.New("无法确认固定安装目录的路径和权限；未继续部署。")
	errExisting  = errors.New("检测到已有 TUN 安装或旧目录。本工具仅用于首次部署，不会覆盖。安装器匹配时请用首页「安装／修复 TUN 组件」；有异常请先核对，不要直接删除目录。")
)

// Verify the same trusted owners/write boundary that the installed native
// verifier requires. Nonstandard/conditional ACL entries fail closed.
func administratorSID(s *windows.SID) bool {
	if s == nil {
		return false
	}
	switch s.String() {
	case "S-1-5-18", "S-1-5-32-544", "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464":
		return true
	}
	return false
}

func trustedACL(h windows.Handle, volumeRoot bool) bool {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || !administratorSID(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	const fileDeleteChild = 0x40 // FILE_DELETE_CHILD (not exported by x/sys)
	mask := uint32(windows.GENERIC_ALL | windows.WRITE_DAC | windows.WRITE_OWNER | fileDeleteChild)
	// Some system volume roots grant Users a right to create other children;
	// only the designated Program Files path and its descendants may be used.
	if !volumeRoot {
		mask |= windows.GENERIC_WRITE | windows.DELETE | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, i, &ace) != nil || ace == nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		// ACCESS_ALLOWED_ACE_TYPE=0; ACCESS_DENIED_ACE_TYPE=1.
		switch ace.Header.AceType {
		case 0:
			if uint32(ace.Mask)&mask != 0 && !administratorSID((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
				return false
			}
		case 1:
		default:
			return false
		}
	}
	return true
}

func pinObject(path string, dir, trusted, volumeRoot bool) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	access, share := uint32(windows.GENERIC_READ), uint32(windows.FILE_SHARE_READ)
	if dir {
		access = windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES | windows.READ_CONTROL
		share |= windows.FILE_SHARE_WRITE
	}
	// Do not follow reparse points, allow deletion, or share a regular file
	// with a writer. Directory handles are kept for all ancestors.
	h, err := windows.CreateFile(p, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != dir || (!dir && info.NumberOfLinks != 1) ||
		(trusted && !trustedACL(h, volumeRoot)) {
		windows.CloseHandle(h)
		return 0, errDirectory
	}
	return h, nil
}

type dirPins []windows.Handle

func (p *dirPins) close() {
	for i := len(*p) - 1; i >= 0; i-- {
		windows.CloseHandle((*p)[i])
	}
	*p = nil
}

func (p *dirPins) add(path string, trusted, volumeRoot bool) error {
	h, err := pinObject(path, true, trusted, volumeRoot)
	if err == nil {
		*p = append(*p, h)
	}
	return err
}

func ordinaryLocalPath(path string) bool {
	v := filepath.VolumeName(path)
	if !filepath.IsAbs(path) || len(v) != 2 || v[1] != ':' || filepath.Clean(path) != path {
		return false
	}
	for _, part := range strings.Split(strings.TrimPrefix(path[len(v):], `\`), `\`) {
		if part != "" && (strings.ContainsAny(part, `:/`) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ")) {
			return false
		}
	}
	root, err := windows.UTF16PtrFromString(v + `\`)
	return err == nil && windows.GetDriveType(root) == windows.DRIVE_FIXED
}

func (p *dirPins) tree(path string, trusted bool) error {
	if !ordinaryLocalPath(path) {
		return errDirectory
	}
	root := filepath.VolumeName(path) + `\`
	if err := p.add(root, trusted, true); err != nil {
		return err
	}
	current := root
	for _, part := range strings.Split(path[len(root):], `\`) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		if err := p.add(current, trusted, false); err != nil {
			return err
		}
	}
	return nil
}

func pinFile(path string, trusted bool) (*os.File, error) {
	h, err := pinObject(path, false, trusted, false)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func pinInput(p *dirPins, path string) (*os.File, error) {
	if !ordinaryLocalPath(path) || p.tree(filepath.Dir(path), false) != nil {
		return nil, errInputPath
	}
	f, err := pinFile(path, false)
	if err != nil {
		return nil, errInputPath
	}
	// Do not pass a drive alias, short name or a different resolved object
	// across the user/admin boundary. Also keep the handle open during UAC.
	buf := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
	if err != nil || n >= uint32(len(buf)) || !strings.EqualFold(windows.UTF16ToString(buf[:n]), `\\?\`+path) {
		f.Close()
		return nil, errInputPath
	}
	return f, nil
}

func withSecurity(sddl string, act func(*windows.SecurityAttributes) error) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	attrs := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	return act(&attrs)
}

func newSecureDir(path, sddl string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return withSecurity(sddl, func(sa *windows.SecurityAttributes) error { return windows.CreateDirectory(p, sa) })
}

func newSecureFile(path, sddl string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	var h windows.Handle
	err = withSecurity(sddl, func(sa *windows.SecurityAttributes) error {
		var createErr error
		h, createErr = windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		return createErr
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func requireAbsent(path string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return errDirectory
	}
	return errExisting
}

type destination struct {
	locks          dirPins
	setup, runtime string
}

func openDestination() (*destination, error) {
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT_PATH)
	if err != nil {
		return nil, errDirectory
	}
	d := &destination{setup: filepath.Join(base, setupDirName), runtime: filepath.Join(base, runtimeDirName)}
	if d.locks.tree(base, true) != nil {
		d.locks.close()
		return nil, errDirectory
	}
	return d, nil
}

func (d *destination) checkFresh() error {
	for _, path := range []string{d.setup, d.runtime} {
		if err := requireAbsent(path); err != nil {
			return err
		}
	}
	return assertIdle()
}

func assertIdle() error {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return errors.New("无法确认相关进程已退出；未继续部署。")
	}
	defer windows.CloseHandle(h)
	entry := windows.ProcessEntry32{}
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(h, &entry); err == nil; err = windows.Process32Next(h, &entry) {
		switch strings.ToLower(windows.UTF16ToString(entry.ExeFile[:])) {
		case "mihomolite.exe", "mihomo.exe", "mihomolite-tun-setup.exe":
			return errors.New("启动器、内核或专用安装器仍在运行。请先正常退出，再部署。")
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return errors.New("无法确认相关进程已退出；未继续部署。")
	}
	return nil
}
