//go:build windows

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

var errInstall = errors.New("TUN 组件安装失败；保持断开，请检查受保护安装目录和待恢复事务")
var errPending = errors.New("检测到未完成的 TUN 安装事务；拒绝覆盖，须管理员核对并恢复")

const targetDirName = "MihomoLite-TUN"
const setupDirName = "MihomoLite-TUN-Setup"
const setupName = "MihomoLite-TUN-Setup.exe"
const journalName = "tun-install-pending.json"
const installedSDDL = "O:BAG:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;GRGX;;;BU)"

var installNames = []string{"MihomoLite.exe", "mihomo.exe", manifestName, signatureName}

func createDirSDDL(path, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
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
func installMutex() (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)")
	if err != nil {
		return 0, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	name, _ := windows.UTF16PtrFromString(`Global\MihomoLite-TUN-v1`)
	h, err := windows.CreateMutex(&sa, false, name)
	if err != nil && h != 0 {
		windows.CloseHandle(h)
		h = 0
	}
	return h, err
}
func writeExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	return err
}
func copyExclusive(from *os.File, to string, limit int64) error {
	f, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(from, limit+1))
	if err == nil && n > limit {
		err = errTrust
	}
	if err == nil {
		err = f.Sync()
	}
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	return err
}
func setInstalledACL(path string) error {
	sd, err := windows.SecurityDescriptorFromString(installedSDDL)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return err
	}
	group, _, err := sd.Group()
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, group, acl, nil)
}
func replaceFile(from, to string) error {
	a, err := windows.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	b, err := windows.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(a, b, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, io.LimitReader(f, maxPayload+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// installBundle intentionally never starts a core or installs itself. Bootstrap
// of this independently trusted executable is a separate administrator action.
func installBundle(bundle string, key ed25519.PublicKey, diagnostic io.Writer) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("安装需要管理员权限；未安装组件")
	}
	if len(key) != ed25519.PublicKeySize {
		return errTrust
	}
	programFiles, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT_PATH)
	if err != nil {
		return errInstall
	}
	self, err := os.Executable()
	if err != nil {
		return errInstall
	}
	self, err = filepath.Abs(self)
	if err != nil {
		return errInstall
	}
	setupDir := filepath.Join(programFiles, setupDirName)
	expected := filepath.Join(setupDir, setupName)
	if !strings.EqualFold(filepath.Clean(self), expected) {
		return errors.New("安装器必须由管理员预先放在受保护的固定路径；未安装组件")
	}
	var trust pins
	defer trust.close()
	if trust.path(setupDir, true) != nil {
		return errInstall
	}
	executable, err := trust.open(expected, false, true, false)
	if err != nil {
		return errInstall
	}
	defer executable.Close()
	mutex, err := installMutex()
	if err != nil {
		return errors.New("已有 TUN 会话、安装或清理操作；拒绝更新")
	}
	defer windows.CloseHandle(mutex)
	var nonce [12]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return errInstall
	}
	stage := filepath.Join(setupDir, "stage-"+hex.EncodeToString(nonce[:]))
	if makePrivateDir(stage) != nil {
		return errInstall
	}
	retainStage := false
	defer func() {
		if !retainStage {
			_ = os.RemoveAll(stage)
		}
	}()
	var source pins
	defer source.close()
	if source.path(bundle, false) != nil {
		return errTrust
	}
	// Copy bounded untrusted inputs to a newly created administrator-only slot;
	// signatures/hashes are checked AGAIN against the copied files, not paths.
	for _, name := range append([]string{manifestName, signatureName}, "MihomoLite.exe", "mihomo.exe", setupName) {
		f, err := source.open(filepath.Join(bundle, name), false, false, false)
		if err != nil {
			return errTrust
		}
		limit := int64(maxPayload)
		if name == manifestName {
			limit = maxManifest
		}
		if name == signatureName {
			limit = ed25519.SignatureSize
		}
		err = copyExclusive(f, filepath.Join(stage, name), limit)
		f.Close()
		if err != nil {
			return errTrust
		}
	}
	m, err := verifyBundle(stage, key)
	if err != nil {
		return errTrust
	}
	if _, err = executable.Seek(0, io.SeekStart); err != nil {
		return errInstall
	}
	for _, f := range m.Files {
		if f.Name == setupName && verifyPayload(executable, f) != nil {
			return errors.New("组件清单不匹配已受保护的安装器；未安装组件")
		}
	}
	target := filepath.Join(programFiles, targetDirName)
	present, err := exists(target)
	if err != nil {
		return errInstall
	}
	if !present {
		if createDirSDDL(target, installedSDDL) != nil {
			return errInstall
		}
	}
	var dest pins
	defer dest.close()
	if dest.path(target, true) != nil {
		return errInstall
	}
	pending := filepath.Join(target, journalName)
	if yes, err := exists(pending); err != nil {
		return errInstall
	} else if yes {
		return errPending
	}
	// Reject a partial receipt or a lower/different build at an equal version.
	haveManifest, err := exists(filepath.Join(target, manifestName))
	if err != nil {
		return errInstall
	}
	haveSig, err := exists(filepath.Join(target, signatureName))
	if err != nil || haveManifest != haveSig {
		return errInstall
	}
	if haveManifest {
		raw, err := readBounded(&dest, filepath.Join(target, manifestName), maxManifest, true)
		if err != nil {
			return errInstall
		}
		sig, err := readBounded(&dest, filepath.Join(target, signatureName), ed25519.SignatureSize, true)
		if err != nil {
			return errInstall
		}
		old, err := verifyInstalledReceipt(raw, sig, key)
		if err != nil || compareVersion(m.Version, old.Version) < 0 {
			return errors.New("已安装发布清单无效或禁止降级；未安装组件")
		}
		if compareVersion(m.Version, old.Version) == 0 {
			for _, of := range old.Files {
				for _, nf := range m.Files {
					if of.Name == nf.Name && (of.SHA256 != nf.SHA256 || of.Size != nf.Size) {
						return errors.New("相同发布版本含不同组件；拒绝覆盖")
					}
				}
			}
		}
	}
	// Hold existing files against mutation while creating private rollback copies.
	before := map[string]bool{}
	beforeHashes := map[string]string{}
	for _, name := range installNames {
		yes, err := exists(filepath.Join(target, name))
		if err != nil {
			return errInstall
		}
		before[name] = yes
		if !yes {
			continue
		}
		f, err := dest.open(filepath.Join(target, name), false, true, false)
		if err != nil {
			return errInstall
		}
		err = copyExclusive(f, filepath.Join(stage, "old-"+name), maxPayload)
		f.Close()
		if err != nil {
			return errInstall
		}
		digest, err := fileSHA(filepath.Join(stage, "old-"+name))
		if err != nil {
			return errInstall
		}
		beforeHashes[name] = digest
		if setInstalledACL(filepath.Join(stage, "old-"+name)) != nil {
			return errInstall
		}
	}
	for _, name := range installNames {
		if setInstalledACL(filepath.Join(stage, name)) != nil {
			return errInstall
		}
	}
	retainStage, err = commitStage(target, stage, m, before, beforeHashes, replaceFile)
	if err == nil {
		// Both protected roots and the global mutex are still held. Maintenance
		// warnings must never turn a verified commit into an install failure.
		maintainSuccessfulBackups(setupDir, target, stage, m.Version, before, beforeHashes, true, diagnostic)
	}
	return err
}

// commitStage is exercised with isolated directories and injected move failures.
// Production callers have already pinned both protected roots and checked ACLs.
func commitStage(target, stage string, m manifest, before map[string]bool, beforeHashes map[string]string, move func(string, string) error) (bool, error) {
	return commitStageWithACL(target, stage, m, before, beforeHashes, move, true)
}

// The production wrapper always enforces trusted ACLs; isolated fixtures use
// their own user-owned temporary files and exercise the same commit logic.
func commitStageWithACL(target, stage string, m manifest, before map[string]bool, beforeHashes map[string]string, move func(string, string) error, trusted bool) (retainStage bool, err error) {
	pending := filepath.Join(target, journalName)
	raw, _ := json.Marshal(struct {
		Schema  int               `json:"schema"`
		Stage   string            `json:"stage"`
		Version string            `json:"version"`
		Before  map[string]bool   `json:"before"`
		Hashes  map[string]string `json:"hashes"`
	}{1, filepath.Base(stage), m.Version, before, beforeHashes})
	if writeExclusive(pending, raw) != nil {
		return true, errPending
	}
	retainStage = true
	// Every operation below is local to fixed protected directories. The journal
	// survives a crash; a subsequent launch refuses to guess how to recover it.
	rollback := func(attempted int) (bool, error) {
		var failures []error
		if attempted > len(installNames) {
			attempted = len(installNames)
		}
		for _, name := range installNames[:attempted] {
			to := filepath.Join(target, name)
			if before[name] {
				if digest, err := fileSHA(to); err == nil && digest == beforeHashes[name] {
					continue
				}
				from := filepath.Join(stage, "old-"+name)
				if err := replaceFile(from, to); err != nil {
					failures = append(failures, err)
				}
			} else {
				if err := os.Remove(to); err != nil && !errors.Is(err, os.ErrNotExist) {
					failures = append(failures, err)
				}
			}
		}
		for _, name := range installNames {
			if before[name] {
				digest, err := fileSHA(filepath.Join(target, name))
				if err != nil || digest != beforeHashes[name] {
					failures = append(failures, errInstall)
				}
			} else if yes, err := exists(filepath.Join(target, name)); err != nil || yes {
				failures = append(failures, errInstall)
			}
		}
		if len(failures) != 0 {
			return retainStage, errPending
		}
		if os.Remove(pending) != nil {
			return retainStage, errPending
		}
		retainStage = false
		return retainStage, nil
	}
	// Keep exact signed receipt bytes for post-commit verification.
	var receiptPins pins
	wantManifest, readErr := readBounded(&receiptPins, filepath.Join(stage, manifestName), maxManifest, false)
	wantSignature, sigErr := readBounded(&receiptPins, filepath.Join(stage, signatureName), ed25519.SignatureSize, false)
	receiptPins.close()
	if readErr != nil || sigErr != nil {
		if _, rollbackErr := rollback(0); rollbackErr != nil {
			return retainStage, errPending
		}
		return retainStage, errInstall
	}
	for i, name := range installNames {
		if move(filepath.Join(stage, name), filepath.Join(target, name)) != nil {
			if _, rollbackErr := rollback(i + 1); rollbackErr != nil {
				return retainStage, errPending
			}
			return retainStage, errInstall
		}
	}
	// Reopen protected payloads and revalidate the actual committed bytes.
	var final pins
	defer final.close()
	for _, f := range m.Files {
		if f.Name == setupName {
			continue
		}
		handle, err := final.open(filepath.Join(target, f.Name), false, trusted, false)
		if err != nil {
			if _, rollbackErr := rollback(len(installNames)); rollbackErr != nil {
				return retainStage, errPending
			}
			return retainStage, errInstall
		}
		err = verifyPayload(handle, f)
		handle.Close()
		if err != nil {
			if _, rollbackErr := rollback(len(installNames)); rollbackErr != nil {
				return retainStage, errPending
			}
			return retainStage, errInstall
		}
	}
	actualManifest, mErr := readBounded(&final, filepath.Join(target, manifestName), maxManifest, trusted)
	actualSignature, sErr := readBounded(&final, filepath.Join(target, signatureName), ed25519.SignatureSize, trusted)
	if mErr != nil || sErr != nil || !bytes.Equal(wantManifest, actualManifest) || !bytes.Equal(wantSignature, actualSignature) {
		if _, rollbackErr := rollback(len(installNames)); rollbackErr != nil {
			return retainStage, errPending
		}
		return retainStage, errInstall
	}
	if err := os.Remove(pending); err != nil {
		return retainStage, errPending
	}
	// Keep the private rollback copies after a successful commit. They are
	// administrator-only recovery evidence, not an active pending transaction.
	return true, nil
}

func lockSystemDLLDirectories() error {
	return windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
}
