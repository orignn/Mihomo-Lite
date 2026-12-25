//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"golang.org/x/sys/windows"
)

const backupKeep = 3
const backupReceiptName = "tun-backup-complete.json"

var backupStagePattern = regexp.MustCompile(`^stage-[0-9a-f]{24}$`)
var errBackup = errors.New("TUN 组件已安装；部分历史备份未能安全整理，已保留现场待核对")

type backupReceipt struct {
	Schema      int           `json:"schema"`
	Stage       string        `json:"stage"`
	Version     string        `json:"version"`
	CompletedAt time.Time     `json:"completedAt"`
	Files       []releaseFile `json:"files"`
}

type backupSnapshot struct {
	dir       string
	receipt   backupReceipt
	files     map[string]*os.File
	directory pins
}

func (b *backupSnapshot) close() {
	for _, f := range b.files {
		_ = f.Close()
	}
	b.directory.close()
}

func backupFileAllowed(name string) bool {
	if name == setupName {
		return true
	}
	for _, installed := range installNames {
		if name == "old-"+installed {
			return true
		}
	}
	return false
}

// Open every file before deleting any. The DELETE handles deny concurrent
// writes/replacement, and a single occupied file leaves the whole backup intact.
func openBackupFile(path string, trusted, deleting bool) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, errBackup
	}
	access := uint32(windows.GENERIC_READ)
	if deleting {
		access |= windows.DELETE
	}
	h, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_READONLY) != 0 || info.NumberOfLinks != 1 || trusted && !trustedBackupACL(h) {
		windows.CloseHandle(h)
		return nil, errBackup
	}
	return os.NewFile(uintptr(h), path), nil
}

func openBackupDir(path string, trusted bool) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, errBackup
	}
	h, err := windows.CreateFile(name, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || trusted && !trustedBackupACL(h) {
		windows.CloseHandle(h)
		return 0, errBackup
	}
	return h, nil
}

func backupFileRecord(name string, f *os.File) (releaseFile, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return releaseFile{}, err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxPayload+1))
	if err != nil || n < 1 || n > maxPayload {
		return releaseFile{}, errBackup
	}
	return releaseFile{Name: name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// The caller holds both protected parent chains and the global install mutex.
// Old unmarked stages are intentionally not promoted to successful backups.
func recordSuccessfulBackup(stage, version string, before map[string]bool, hashes map[string]string, completed time.Time, trusted bool) error {
	return recordBackupReceipt(stage, version, before, hashes, completed, trusted, writeExclusive)
}

func recordBackupReceipt(stage, version string, before map[string]bool, hashes map[string]string, completed time.Time, trusted bool, write func(string, []byte) error) error {
	if !filepath.IsAbs(stage) || !backupStagePattern.MatchString(filepath.Base(stage)) || !versionPattern.MatchString(version) || completed.IsZero() {
		return errBackup
	}
	var p pins
	defer p.close()
	if _, err := p.open(stage, true, trusted, false); err != nil {
		return err
	}
	expected := map[string]bool{setupName: true}
	for _, name := range installNames {
		if before[name] {
			expected["old-"+name] = true
		}
	}
	entries, err := os.ReadDir(stage)
	if err != nil || len(entries) != len(expected) {
		return errBackup
	}
	if trusted {
		// Normalize stage/setupName owner & ACL before openBackupFile validates
		// trustedBackupACL (needed under GPO "Default owner = Object creator").
		if err := setInstalledACL(filepath.Join(stage, setupName)); err != nil {
			return errBackup
		}
	}
	receipt := backupReceipt{Schema: 1, Stage: filepath.Base(stage), Version: version, CompletedAt: completed.UTC()}
	for _, entry := range entries {
		if !expected[entry.Name()] {
			return errBackup
		}
		f, err := openBackupFile(filepath.Join(stage, entry.Name()), trusted, false)
		if err != nil {
			return err
		}
		r, err := backupFileRecord(entry.Name(), f)
		_ = f.Close()
		if err != nil {
			return err
		}
		if entry.Name() != setupName && hashes[entry.Name()[4:]] != r.SHA256 {
			return errBackup
		}
		receipt.Files = append(receipt.Files, r)
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	markerPath := filepath.Join(stage, backupReceiptName)
	if err := write(markerPath, raw); err != nil {
		return err
	}
	if trusted {
		// Allow Users read-only browsing of completed backups so Windows File
		// Explorer does not prompt to grant permanent FullControl ACEs.
		for _, path := range []string{stage, filepath.Join(stage, setupName), markerPath} {
			if err := setInstalledACL(path); err != nil {
				return errBackup
			}
		}
	}
	return nil
}

func openSuccessfulBackup(stage string, trusted, deleting bool) (_ *backupSnapshot, err error) {
	if !filepath.IsAbs(stage) || !backupStagePattern.MatchString(filepath.Base(stage)) {
		return nil, errBackup
	}
	b := &backupSnapshot{dir: stage, files: map[string]*os.File{}}
	defer func() {
		if err != nil {
			b.close()
		}
	}()
	if dirHandle, openErr := openBackupDir(stage, trusted); openErr != nil {
		err = openErr
		return nil, err
	} else {
		b.directory.handles = append(b.directory.handles, dirHandle)
	}
	marker, err := openBackupFile(filepath.Join(stage, backupReceiptName), trusted, deleting)
	if err != nil {
		return nil, err
	}
	b.files[backupReceiptName] = marker
	raw, err := io.ReadAll(io.LimitReader(marker, maxManifest+1))
	if err != nil || len(raw) > maxManifest || strictJSON(raw) != nil {
		return nil, errBackup
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&b.receipt) != nil || b.receipt.Schema != 1 || b.receipt.Stage != filepath.Base(stage) || !versionPattern.MatchString(b.receipt.Version) || b.receipt.CompletedAt.IsZero() || len(b.receipt.Files) < 1 || len(b.receipt.Files) > 5 {
		return nil, errBackup
	}
	for _, r := range b.receipt.Files {
		if !backupFileAllowed(r.Name) || b.files[r.Name] != nil || r.Size < 1 || r.Size > maxPayload || !digestPattern.MatchString(r.SHA256) {
			return nil, errBackup
		}
		f, openErr := openBackupFile(filepath.Join(stage, r.Name), trusted, deleting)
		if openErr != nil {
			return nil, openErr
		}
		b.files[r.Name] = f
		if verifyPayload(f, r) != nil {
			return nil, errBackup
		}
	}
	if b.files[setupName] == nil {
		return nil, errBackup
	}
	entries, err := os.ReadDir(stage)
	if err != nil || len(entries) != len(b.files) {
		return nil, errBackup
	}
	for _, entry := range entries {
		if b.files[entry.Name()] == nil {
			return nil, errBackup
		}
	}
	return b, nil
}

func markBackupDeleted(h windows.Handle) error {
	remove := byte(1)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, 1)
}

func removeSuccessfulBackup(stage string, trusted bool) error {
	return removeSuccessfulBackupWith(stage, trusted, markBackupDeleted)
}

func removeSuccessfulBackupWith(stage string, trusted bool, dispose func(windows.Handle) error) error {
	b, err := openSuccessfulBackup(stage, trusted, true)
	if err != nil {
		return err
	}
	defer b.close()
	// Switch from the enumeration pin to a DELETE handle and compare file IDs.
	// Do this before deleting any file, so an occupied directory also stays intact.
	var original windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(b.directory.handles[0], &original) != nil {
		return errBackup
	}
	b.directory.close()
	path, err := windows.UTF16PtrFromString(stage)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(path, windows.DELETE|windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	b.directory.handles = append(b.directory.handles, h)
	var actual windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(h, &actual) != nil || actual.VolumeSerialNumber != original.VolumeSerialNumber || actual.FileIndexHigh != original.FileIndexHigh || actual.FileIndexLow != original.FileIndexLow || actual.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || actual.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || trusted && !trustedBackupACL(h) {
		return errBackup
	}
	// The marker goes last. A failed/partial cleanup cannot authenticate again.
	names := make([]string, 0, len(b.receipt.Files)+1)
	for _, r := range b.receipt.Files {
		names = append(names, r.Name)
	}
	names = append(names, backupReceiptName)
	for _, name := range names {
		f := b.files[name]
		if err := dispose(windows.Handle(f.Fd())); err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		delete(b.files, name)
	}
	// Delete this exact, now-empty directory by handle. A late unknown child
	// makes this fail; it is never traversed or deleted.
	return dispose(h)
}

// trusted is always true in production. Isolated tests use synthetic ACLs.
// Cleanup is best-effort maintenance, never a reason to roll back an install.
func pruneSuccessfulBackups(setup, target, current string, trusted bool) error {
	if !filepath.IsAbs(setup) || !filepath.IsAbs(target) || filepath.Dir(current) != setup || !backupStagePattern.MatchString(filepath.Base(current)) {
		return errBackup
	}
	var roots pins
	defer roots.close()
	if err := roots.path(setup, trusted); err != nil {
		return err
	}
	if err := roots.path(target, trusted); err != nil {
		return err
	}
	if pending, err := exists(filepath.Join(target, journalName)); err != nil || pending {
		return errBackup
	}
	currentBackup, err := openSuccessfulBackup(current, trusted, false)
	if err != nil {
		return err
	}
	currentBackup.close()
	entries, err := os.ReadDir(setup)
	if err != nil {
		return err
	}
	type candidate struct {
		path string
		time time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		path := filepath.Join(setup, entry.Name())
		if path == current || !backupStagePattern.MatchString(entry.Name()) {
			continue
		}
		b, err := openSuccessfulBackup(path, trusted, false)
		if err != nil {
			continue // Unknown, unmarked, changed or occupied stages stay intact.
		}
		candidates = append(candidates, candidate{path, b.receipt.CompletedAt})
		b.close()
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].time.Equal(candidates[j].time) {
			return candidates[i].path > candidates[j].path
		}
		return candidates[i].time.After(candidates[j].time)
	})
	var failures []error
	for i := backupKeep - 1; i < len(candidates); i++ {
		if pending, err := exists(filepath.Join(target, journalName)); err != nil || pending {
			return errBackup
		}
		if err := removeSuccessfulBackup(candidates[i].path, trusted); err != nil {
			failures = append(failures, errBackup)
		}
	}
	return errors.Join(failures...)
}

func maintainSuccessfulBackups(setup, target, stage, version string, before map[string]bool, hashes map[string]string, trusted bool, diagnostic io.Writer) {
	if err := recordSuccessfulBackup(stage, version, before, hashes, time.Now(), trusted); err != nil {
		_, _ = io.WriteString(diagnostic, errBackup.Error()+"\n")
		return
	}
	if err := pruneSuccessfulBackups(setup, target, stage, trusted); err != nil {
		_, _ = io.WriteString(diagnostic, errBackup.Error()+"\n")
	}
}
