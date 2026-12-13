package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestNormalizeTunCachePath(t *testing.T) {
	for _, path := range []string{"ruleset/test.mrs", "./ruleset/test.mrs", "规则/公开.mrs"} {
		if _, ok := normalizeTunCachePath(path); !ok {
			t.Fatalf("safe relative path rejected: %q", path)
		}
	}
	for _, path := range []string{"", ".", "..", "./", "././rules", "../rules", "./../rules", "/rules", `\\server\rules`, `C:\rules`, "rules/../file", "rules//file", "rules/", "rules/file:ads", "rules/file.", "rules/file ", "rules/NUL", "rules/COM9.list", "rules/COM².list", "rules/LPT³.list", "rules/CONOUT$", "rules/a?b", "rules/a\x00b"} {
		if _, ok := normalizeTunCachePath(path); ok {
			t.Fatalf("unsafe relative path accepted: %q", path)
		}
	}
}

func TestReadTunCacheResourceRegularAndSizeLimits(t *testing.T) {
	root := t.TempDir()
	want := []byte("example.invalid\n")
	if err := os.WriteFile(filepath.Join(root, "valid"), want, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readTunCacheResource(root, "./valid")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("handle-based cache read: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "empty"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	large, err := os.Create(filepath.Join(root, "large"))
	if err != nil {
		t.Fatal(err)
	}
	if err := large.Truncate(tunBundleMaxResource + 1); err != nil {
		large.Close()
		t.Fatal(err)
	}
	if err := large.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"empty", "directory", "large", "missing", "../valid"} {
		if _, err := readTunCacheResource(root, path); err == nil {
			t.Fatalf("invalid cache file accepted: %s", path)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readTunCacheResourceContext(ctx, root, "valid"); err != context.Canceled {
		t.Fatal("cancelled cache read accepted")
	}
}

func TestReadTunCacheResourceRejectsHardLinksAndWriters(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.WriteFile(source, []byte("example.invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"source", "linked"} {
		if _, err := readTunCacheResource(root, path); err == nil {
			t.Fatal("multiply linked file accepted")
		}
	}
	file := filepath.Join(root, "written")
	if err := os.WriteFile(file, []byte("example.invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if _, err := readTunCacheResource(root, "written"); err == nil {
		t.Fatal("cache read accepted a concurrently writable file")
	}
}

// Mount-point junctions exercise the directory redirection boundary even on
// machines without symlink privileges. Every target is a fresh test directory.
func TestReadTunCacheResourceRejectsJunctions(t *testing.T) {
	for _, kind := range []string{"ancestor", "data-root"} {
		t.Run(kind, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "file"), []byte("example.invalid\n"), 0600); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(root, "linked")
			tunTestCreateJunction(t, link, outside)
			dataDir, relative := root, "linked/file"
			if kind == "data-root" {
				dataDir, relative = link, "file"
			}
			if _, err := readTunCacheResource(dataDir, relative); err == nil {
				t.Fatal("junction crossed the exact-cache boundary")
			}
		})
	}
}

func tunTestCreateJunction(t *testing.T, link, target string) {
	t.Helper()
	if !filepath.IsAbs(link) || !filepath.IsAbs(target) {
		t.Fatal("absolute test paths required")
	}
	if err := os.Mkdir(link, 0700); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(link)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	sub, err := windows.UTF16FromString(`\??\` + target)
	if err != nil {
		t.Fatal(err)
	}
	print, err := windows.UTF16FromString(target)
	if err != nil {
		t.Fatal(err)
	}
	path := append(sub, print...)
	buffer := make([]byte, 16+len(path)*2)
	binary.LittleEndian.PutUint32(buffer[0:4], 0xa0000003) // IO_REPARSE_TAG_MOUNT_POINT
	binary.LittleEndian.PutUint16(buffer[4:6], uint16(len(buffer)-8))
	binary.LittleEndian.PutUint16(buffer[10:12], uint16((len(sub)-1)*2))
	binary.LittleEndian.PutUint16(buffer[12:14], uint16(len(sub)*2))
	binary.LittleEndian.PutUint16(buffer[14:16], uint16((len(print)-1)*2))
	for i, v := range path {
		binary.LittleEndian.PutUint16(buffer[16+i*2:], v)
	}
	var returned uint32
	if err := windows.DeviceIoControl(h, 0x000900a4, &buffer[0], uint32(len(buffer)), nil, 0, &returned, nil); err != nil {
		t.Fatal(err)
	}
}

func TestReadTunCacheResourceRejectsReparsePoints(t *testing.T) {
	for _, kind := range []string{"file", "ancestor", "data-root"} {
		t.Run(kind, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "file"), []byte("example.invalid\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			dataDir, relative := root, "linked"
			switch kind {
			case "file":
				err = os.Symlink(filepath.Join(outside, "file"), filepath.Join(root, "linked"))
			case "ancestor":
				err = os.Symlink(outside, filepath.Join(root, "linked"))
				relative = "linked/file"
			case "data-root":
				dataDir, relative = filepath.Join(root, "linked"), "file"
				err = os.Symlink(outside, dataDir)
			}
			if err != nil {
				t.Skipf("test-only symlink unavailable: %v", err)
			}
			if _, err := readTunCacheResource(dataDir, relative); err == nil {
				t.Fatal("reparse point crossed the exact-cache boundary")
			}
		})
	}
}
