//go:build windows

package main

import (
	"crypto/ed25519"
	"errors"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

const manifestName = "tun-release.json"
const signatureName = "tun-release.sig"
const privateSDDL = "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

type pins struct{ handles []windows.Handle }

func (p *pins) close() {
	for i := len(p.handles) - 1; i >= 0; i-- {
		windows.CloseHandle(p.handles[i])
	}
	p.handles = nil
}
func trustedSID(s *windows.SID) bool {
	if s == nil {
		return false
	}
	switch s.String() {
	case "S-1-5-18", "S-1-5-32-544", "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464":
		return true
	}
	return false
}
func trustedACL(h windows.Handle, root bool) bool {
	return trustedACLWithExtra(h, root, nil)
}

func elevatedAdminUserSID() *windows.SID {
	token := windows.GetCurrentProcessToken()
	if !token.IsElevated() {
		return nil
	}
	user, err := token.GetTokenUser()
	if err != nil || user == nil {
		return nil
	}
	return user.User.Sid
}

// trustedBackupACL keeps the strict trusted Owner requirement (SYSTEM /
// Administrators / TrustedInstaller) while also tolerating an explicit ACE for
// the currently elevated administrator account (for example, added when File
// Explorer prompts "Continue" on a private backup folder).
func trustedBackupACL(h windows.Handle) bool {
	return trustedACLWithExtra(h, false, elevatedAdminUserSID())
}

func trustedACLWithExtra(h windows.Handle, root bool, extraAdmin *windows.SID) bool {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || !trustedSID(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	mask := uint32(windows.GENERIC_ALL | windows.WRITE_DAC | windows.WRITE_OWNER | 0x40)
	if !root {
		mask |= windows.GENERIC_WRITE | windows.DELETE | 0x116
	}
	for n := uint32(0); n < uint32(acl.AceCount); n++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(acl, n, &ace) != nil || ace == nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		switch ace.Header.AceType {
		case 0:
			if uint32(ace.Mask)&mask != 0 {
				sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
				if !trustedSID(sid) && (extraAdmin == nil || !sid.Equals(extraAdmin)) {
					return false
				}
			}
		case 1:
		default:
			return false
		}
	}
	return true
}
func (p *pins) open(path string, dir, trusted, root bool) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, errTrust
	}
	access, share := uint32(windows.GENERIC_READ), uint32(windows.FILE_SHARE_READ)
	if dir {
		access = windows.READ_CONTROL | windows.FILE_READ_ATTRIBUTES
		share |= windows.FILE_SHARE_WRITE
	}
	h, err := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != dir || !dir && info.NumberOfLinks != 1 || trusted && !trustedACL(h, root) {
		windows.CloseHandle(h)
		return nil, errTrust
	}
	if dir {
		p.handles = append(p.handles, h)
		return nil, nil
	}
	return os.NewFile(uintptr(h), path), nil
}
func (p *pins) path(path string, trusted bool) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return errTrust
	}
	volume := filepath.VolumeName(absolute)
	if len(volume) != 2 || volume[1] != ':' {
		return errTrust
	}
	root := volume + `\`
	ptr, _ := windows.UTF16PtrFromString(root)
	if windows.GetDriveType(ptr) != windows.DRIVE_FIXED {
		return errTrust
	}
	if _, err = p.open(root, true, trusted, true); err != nil {
		return err
	}
	current := root
	for _, part := range strings.Split(strings.TrimPrefix(absolute, root), `\`) {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, ":/") {
			return errTrust
		}
		current = filepath.Join(current, part)
		if _, err = p.open(current, true, trusted, false); err != nil {
			return err
		}
	}
	return nil
}
func readBounded(p *pins, path string, max int64, trusted bool) ([]byte, error) {
	f, err := p.open(path, false, trusted, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, errTrust
	}
	return b, nil
}
func verifyBundle(dir string, key ed25519.PublicKey) (manifest, error) {
	var p pins
	defer p.close()
	if p.path(dir, false) != nil {
		return manifest{}, errTrust
	}
	raw, err := readBounded(&p, filepath.Join(dir, manifestName), maxManifest, false)
	if err != nil {
		return manifest{}, errTrust
	}
	sig, err := readBounded(&p, filepath.Join(dir, signatureName), ed25519.SignatureSize, false)
	if err != nil {
		return manifest{}, errTrust
	}
	m, err := verifyManifest(raw, sig, key)
	if err != nil {
		return manifest{}, errTrust
	}
	for _, r := range m.Files {
		f, err := p.open(filepath.Join(dir, r.Name), false, false, false)
		if err != nil {
			return manifest{}, errTrust
		}
		err = verifyPayload(f, r)
		f.Close()
		if err != nil {
			return manifest{}, errTrust
		}
	}
	return m, nil
}
func makePrivateDir(path string) error {
	sd, err := windows.SecurityDescriptorFromString(privateSDDL)
	if err != nil {
		return err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.CreateDirectory(ptr, &sa)
}
func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
