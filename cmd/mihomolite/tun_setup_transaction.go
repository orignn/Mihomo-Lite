package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
)

var errTunSetupTransaction = errors.New("TUN 组件准备失败；未激活新组件")

// stageAndCommitTunSetup copies only the two runtime payloads into a fresh,
// exclusive slot. The caller MUST first authenticate trusted's signature and
// bind it to its expected release. This routine intentionally does not verify
// signatures or enforce the pinned production core digest a second time.
//
// protectedRoot and every ancestor must already be administrator-controlled.
// Lstat rejection of symlinks is defense in depth, NOT a substitute for ACLs or
// directory-handle pinning against concurrent path replacement. Inputs must be
// already-opened/pinned readers. This function does not establish their trust.
//
// commit receives the absolute, complete verified slot and MUST atomically
// replace the active pointer, leaving the old pointer unchanged on ANY error.
// It must not execute a payload or partially switch files. A nil commit is
// rejected. Cancellation before commit prevents activation; once commit starts,
// commit owns atomicity (a successful commit is not reported as cancellation).
// Old slots and failed staging slots are retained; no deletion is performed.
func stageAndCommitTunSetup(ctx context.Context, trusted tunReleaseManifest, payloads map[string]io.Reader, protectedRoot string, commit func(context.Context, string) error) (string, error) {
	if ctx == nil || commit == nil {
		return "", errTunSetupTransaction
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	files, err := tunSetupPayloadFiles(trusted, payloads)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(protectedRoot) || filepath.Clean(protectedRoot) != protectedRoot {
		return "", errTunSetupTransaction
	}
	if err := tunSetupCheckDirectoryChain(protectedRoot); err != nil {
		return "", err
	}
	slot, err := os.MkdirTemp(protectedRoot, "slot-")
	if err != nil {
		return "", errTunSetupTransaction
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := tunSetupCheckDirectoryChain(slot); err != nil {
			return "", err
		}
		path := filepath.Join(slot, file.Name)
		target, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err != nil {
			return "", errTunSetupTransaction
		}
		err = copyAndVerifyTunSetupPayload(ctx, target, payloads[file.Name], file)
		closeErr := target.Close()
		if err != nil {
			return "", err
		}
		if closeErr != nil {
			return "", errTunSetupTransaction
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := tunSetupCheckDirectoryChain(slot); err != nil {
		return "", err
	}
	// Reopen and verify the complete group immediately before activation. Never
	// let a successful first-file copy activate an incomplete second-file set.
	for _, file := range files {
		path := filepath.Join(slot, file.Name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || tunSetupReparse(info) {
			return "", errTunSetupTransaction
		}
		input, err := os.Open(path)
		if err != nil {
			return "", errTunSetupTransaction
		}
		err = verifyTunReleasePayload(tunSetupContextReader{ctx, input}, file)
		closeErr := input.Close()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil || closeErr != nil {
			return "", errTunSetupTransaction
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := commit(ctx, slot); err != nil {
		return "", err
	}
	return slot, nil
}

func tunSetupPayloadFiles(trusted tunReleaseManifest, payloads map[string]io.Reader) ([]tunReleaseFile, error) {
	if trusted.Schema != 1 || trusted.Platform != "windows-amd64" || !tunReleaseVersionPattern.MatchString(trusted.Version) || len(payloads) != 2 || (len(trusted.Files) != 2 && len(trusted.Files) != 3) {
		return nil, errTunSetupTransaction
	}
	byName := make(map[string]tunReleaseFile)
	for _, file := range trusted.Files {
		if file.Name != "MihomoLite.exe" && file.Name != "mihomo.exe" && file.Name != "MihomoLite-TUN-Setup.exe" {
			return nil, errTunSetupTransaction
		}
		if _, exists := byName[file.Name]; exists || file.Size < 1 || file.Size > 95<<20 || !tunReleaseDigestPattern.MatchString(file.SHA256) {
			return nil, errTunSetupTransaction
		}
		byName[file.Name] = file
	}
	files := make([]tunReleaseFile, 0, 2)
	for _, name := range []string{"MihomoLite.exe", "mihomo.exe"} {
		file, ok := byName[name]
		if !ok || payloads[name] == nil {
			return nil, errTunSetupTransaction
		}
		files = append(files, file)
	}
	return files, nil
}

func tunSetupCheckDirectoryChain(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || tunSetupReparse(info) {
			return errTunSetupTransaction
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
	}
}

// FileInfo.Sys exposes Win32FileAttributeData through the standard library.
// Reflect only this documented data shape so the transaction remains portable
// without build-tagged files or a platform syscall dependency. Fail closed if
// Windows stops exposing its FileAttributes field; reparse tags include junctions.
func tunSetupReparse(info os.FileInfo) bool {
	if info.Mode()&os.ModeSymlink != 0 {
		return true
	}
	if runtime.GOOS != "windows" {
		return false
	}
	v := reflect.ValueOf(info.Sys())
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return true
	}
	v = v.Elem()
	if v.Kind() != reflect.Struct {
		return true
	}
	attr := v.FieldByName("FileAttributes")
	return !attr.IsValid() || attr.Kind() != reflect.Uint32 || attr.Uint()&0x400 != 0
}

type tunSetupContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r tunSetupContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func copyAndVerifyTunSetupPayload(ctx context.Context, target *os.File, reader io.Reader, file tunReleaseFile) error {
	n, err := io.Copy(target, io.LimitReader(tunSetupContextReader{ctx, reader}, file.Size+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || n != file.Size {
		return errTunSetupTransaction
	}
	if _, err := target.Seek(0, io.SeekStart); err != nil {
		return errTunSetupTransaction
	}
	if err := verifyTunReleasePayload(tunSetupContextReader{ctx, target}, file); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errTunSetupTransaction
	}
	if err := target.Sync(); err != nil {
		return errTunSetupTransaction
	}
	return nil
}
