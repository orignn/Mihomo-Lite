package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

// Keep Mihomo's conventional ./ruleset/file notation, without permitting
// traversal, Win32 name aliases, device names, ADS, or alternate separators.
func normalizeTunCachePath(rel string) (string, bool) {
	if len(rel) == 0 || len(rel) > 4096 || !utf8.ValidString(rel) || filepath.IsAbs(rel) || filepath.VolumeName(rel) != "" || strings.ContainsAny(rel, `\:<>"|?*`) {
		return "", false
	}
	rel = strings.TrimPrefix(rel, "./")
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 || strings.TrimSpace(part) != part || strings.TrimRight(part, ". ") != part {
			return "", false
		}
		for _, r := range part {
			if unicode.IsControl(r) || !unicode.IsPrint(r) {
				return "", false
			}
		}
		base := strings.ToUpper(strings.SplitN(part, ".", 2)[0])
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || base == "CONIN$" || base == "CONOUT$" || len([]rune(base)) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && strings.ContainsAny(base[3:], "123456789¹²³") {
			return "", false
		}
	}
	return rel, true
}

func validTunCachePath(rel string) bool {
	_, ok := normalizeTunCachePath(rel)
	return ok
}

func readTunCacheResource(dataDir, rel string) ([]byte, error) {
	return readTunCacheResourceContext(context.Background(), dataDir, rel)
}

// Every ancestor is opened without FILE_SHARE_DELETE and with
// OPEN_REPARSE_POINT. Pins survive until the bounded read completes: no
// Lstat/Open race can redirect an exact provider cache to another user file.
// The final handle denies concurrent writers and rejects hard links/devices.
// This is ordinary-privilege read-only acquisition, not a trusted-code boundary;
// both sides still validate and hash the resulting rule bytes independently.
func readTunCacheResourceContext(ctx context.Context, dataDir, rel string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rel, ok := normalizeTunCachePath(rel)
	if !ok || dataDir == "" {
		return nil, errTunResourceBundle
	}
	root, err := filepath.Abs(dataDir)
	volume := filepath.VolumeName(root)
	if err != nil || len(volume) != 2 || volume[1] != ':' {
		return nil, errTunResourceBundle
	}
	var pins []windows.Handle
	defer func() {
		for i := len(pins) - 1; i >= 0; i-- {
			_ = windows.CloseHandle(pins[i])
		}
	}()
	open := func(path string, directory bool) (windows.Handle, uint64, error) {
		name, e := windows.UTF16PtrFromString(path)
		if e != nil || ctx.Err() != nil {
			return 0, 0, errTunResourceBundle
		}
		access, share := uint32(windows.GENERIC_READ), uint32(windows.FILE_SHARE_READ)
		if directory {
			access, share = windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE
		}
		h, e := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if e != nil {
			return 0, 0, errTunResourceBundle
		}
		var info windows.ByHandleFileInformation
		kind, typeErr := windows.GetFileType(h)
		if windows.GetFileInformationByHandle(h, &info) != nil || typeErr != nil || kind != windows.FILE_TYPE_DISK || info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory || !directory && info.NumberOfLinks != 1 {
			_ = windows.CloseHandle(h)
			return 0, 0, errTunResourceBundle
		}
		size := uint64(info.FileSizeHigh)<<32 | uint64(info.FileSizeLow)
		if !directory && (size == 0 || size > tunBundleMaxResource) {
			_ = windows.CloseHandle(h)
			return 0, 0, errTunResourceBundle
		}
		return h, size, nil
	}
	path := volume + `\`
	pinDirectory := func(path string) error {
		h, _, e := open(path, true)
		if e == nil {
			pins = append(pins, h)
		}
		return e
	}
	if pinDirectory(path) != nil {
		return nil, errTunResourceBundle
	}
	// Pin the fixed data root AND the declared cache's relative parents.
	parents := strings.TrimPrefix(filepath.Dir(filepath.Join(root, filepath.FromSlash(rel))), path)
	for _, part := range strings.Split(parents, `\`) {
		if part == "" {
			continue
		}
		path = filepath.Join(path, part)
		if pinDirectory(path) != nil {
			return nil, errTunResourceBundle
		}
	}
	target := filepath.Join(root, filepath.FromSlash(rel))
	h, size, err := open(target, false)
	if err != nil {
		return nil, errTunResourceBundle
	}
	f := os.NewFile(uintptr(h), target)
	if f == nil {
		_ = windows.CloseHandle(h)
		return nil, errTunResourceBundle
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(tunCacheContextReader{ctx, f}, tunBundleMaxResource+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || uint64(len(data)) != size || len(data) == 0 || len(data) > tunBundleMaxResource {
		return nil, errTunResourceBundle
	}
	return data, nil
}

type tunCacheContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r tunCacheContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
