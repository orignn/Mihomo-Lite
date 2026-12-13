package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newTestLog(t *testing.T, limit int64) (*rotatingLog, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.log")
	w, err := openRotatingLog(path, limit, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w, path
}

func TestRotatingLogRetention(t *testing.T) {
	w, path := newTestLog(t, 8)
	input := "0000000011111111222222223333333344444444Z"
	if n, err := w.Write([]byte(input)); err != nil || n != len(input) {
		t.Fatalf("write: %d %v", n, err)
	}
	for suffix, want := range map[string]string{"": "Z", ".1": "44444444", ".2": "33333333", ".3": "22222222"} {
		got, err := os.ReadFile(path + suffix)
		if err != nil || string(got) != want {
			t.Fatalf("slot %s: %q %v", suffix, got, err)
		}
	}
	if _, err := os.Stat(path + ".4"); !os.IsNotExist(err) {
		t.Fatal("unexpected extra backup")
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}

func TestRotatingLogLegacyAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.log")
	legacy := bytes.Repeat([]byte("L"), 100)
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	w, err := openRotatingLog(path, 8, 3)
	if err != nil {
		t.Fatal(err)
	}
	if w.Tail() != "" {
		t.Fatal("previous session leaked into tail")
	}
	if _, err := w.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	got, err := os.ReadFile(path + ".1")
	if err != nil || !bytes.Equal(got, legacy) {
		t.Fatal("legacy log not preserved")
	}
	w, err = openRotatingLog(path, 8, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if _, err := w.Write([]byte("again!")); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(path + ".1")
	if string(got) != "newagain" {
		t.Fatalf("restart append: %q", got)
	}
}

func TestRotatingLogConcurrentAndTail(t *testing.T) {
	w, path := newTestLog(t, 1024)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if _, err := w.Write(bytes.Repeat([]byte("x"), 100)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if len(w.Tail()) != 64<<10 {
		t.Fatal("tail is not bounded")
	}
	for _, suffix := range []string{"", ".1", ".2", ".3"} {
		info, err := os.Stat(path + suffix)
		if err != nil || info.Size() > 1024 {
			t.Fatalf("size: %v %v", info, err)
		}
	}
}

func TestRotatingLogFailure(t *testing.T) {
	w, path := newTestLog(t, 4)
	if err := os.WriteFile(path+".2", []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".3", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path+".3", "blocked"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("12345")); err == nil {
		t.Fatal("rotation error hidden")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "1234" {
		t.Fatal("active log damaged on failed rotation")
	}
}

func TestRotatingLogChildOutput(t *testing.T) {
	if os.Getenv("MIHOMOLITE_LOG_CHILD") == "1" {
		fmt.Fprint(os.Stdout, strings.Repeat("o", 16000))
		fmt.Fprint(os.Stderr, "level=fatal synthetic-private-token")
		return
	}
	w, path := newTestLog(t, 1024)
	cmd := exec.Command(os.Args[0], "-test.run=^TestRotatingLogChildOutput$")
	cmd.Env = append(os.Environ(), "MIHOMOLITE_LOG_CHILD=1")
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	err := startupExitErrorText(errors.New("exit"), w.Tail())
	if !errors.Is(err, errConnectionPolicyPermanent) || strings.Contains(err.Error(), "synthetic-private-token") {
		t.Fatal("diagnostic lost or leaked")
	}
	if info, err := os.Stat(path + ".3"); err != nil || info.Size() != 1024 {
		t.Fatalf("child did not rotate: %v", err)
	}
}
