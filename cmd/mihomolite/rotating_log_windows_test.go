//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func openLogWithoutDeleteShare(t *testing.T, path string) windows.Handle {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return handle
}

func TestRotatingSessionDefersForLockedSlotAndRecovers(t *testing.T) {
	session, err := newSessionLogSet(t.TempDir()).start("mihomo")
	if err != nil {
		t.Fatal(err)
	}
	defer session.current.Close()
	session.current.maxBytes = 4
	for _, text := range []string{"AAAA", "BBBB", "CCCC", "DDDD"} {
		if n, err := session.current.Write([]byte(text)); err != nil || n != len(text) {
			t.Fatalf("seed log %q: %d %v", text, n, err)
		}
	}
	path := session.path
	for suffix, want := range map[string]string{"": "DDDD", ".1": "CCCC", ".2": "BBBB", ".3": "AAAA"} {
		got, err := os.ReadFile(path + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("initial slot %s: %q %v", suffix, got, err)
		}
	}

	handle := openLogWithoutDeleteShare(t, path+".2")
	if n, err := session.current.Write([]byte("EEEE")); err != nil || n != 4 {
		_ = windows.CloseHandle(handle)
		t.Fatalf("locked rotation should preserve this output in the active file: %d %v", n, err)
	}
	for suffix, want := range map[string]string{"": "DDDDEEEE", ".1": "CCCC", ".2": "BBBB", ".3": "AAAA"} {
		got, err := os.ReadFile(path + suffix)
		if err != nil || string(got) != want {
			_ = windows.CloseHandle(handle)
			t.Fatalf("locked slot %s changed: %q %v", suffix, got, err)
		}
	}
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	if n, err := session.current.Write([]byte("FFFF")); err != nil || n != 4 {
		t.Fatalf("rotation did not recover after releasing the handle: %d %v", n, err)
	}
	for suffix, want := range map[string]string{"": "FFFF", ".1": "DDDDEEEE", ".2": "CCCC", ".3": "BBBB"} {
		got, err := os.ReadFile(path + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("recovered slot %s: %q %v", suffix, got, err)
		}
	}
}

func TestSessionLogPruningSkipsLockedOldest(t *testing.T) {
	sessionLogTestLocation(t)
	dir := t.TempDir()
	var oldest string
	for i := 0; i < logRetainedSessionsPerKind; i++ {
		name := "launcher-" + time.Date(2026, 12, 1+i, 0, 0, 0, 0, time.Local).Format("2006-01-02_15-04-05") + ".log"
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(fmt.Sprintf("session %d", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldest = path
		}
	}
	handle := openLogWithoutDeleteShare(t, oldest)
	defer windows.CloseHandle(handle)
	logs := newSessionLogSet(dir)
	logs.now = func() time.Time { return time.Date(2026, 12, 6, 0, 0, 0, 0, time.Local) }
	current, err := logs.start("launcher")
	if err != nil {
		t.Fatalf("locked historical log prevented a new launcher session: %v", err)
	}
	defer logs.stop(current)
	if _, err := os.Stat(oldest); err != nil {
		t.Fatalf("locked oldest session was removed: %v", err)
	}
	secondOldest := filepath.Join(dir, "launcher-"+time.Date(2026, 12, 2, 0, 0, 0, 0, time.Local).Format("2006-01-02_15-04-05")+".log")
	if _, err := os.Stat(secondOldest); !os.IsNotExist(err) {
		t.Fatalf("retention did not continue to the next-oldest session: %v", err)
	}
	count := 0
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		_, kind, _, _, rotation, ok := sessionLogFileIdentity(entry.Name())
		if ok && kind == "launcher" && rotation == 0 {
			count++
		}
	}
	if count != logRetainedSessionsPerKind {
		t.Fatalf("retained %d launcher sessions, want %d", count, logRetainedSessionsPerKind)
	}
}
