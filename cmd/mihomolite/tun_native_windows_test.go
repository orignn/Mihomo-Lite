package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Exercise real local IPC, not elevation, interfaces, routes or proxy settings.
func TestTunNativeStartupBudgetCoversVerifiedSnapshot(t *testing.T) {
	if tunNativeStartupWait < 90*time.Second {
		t.Fatal("snapshot receive and MRS validation cannot use the old 40-second deadline")
	}
}

func TestTunNativePipeRoundTrip(t *testing.T) {
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(nonce[:])
	server, err := createTunPipe(id)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(server)
	if other, err := createTunPipe(id); err == nil {
		windows.CloseHandle(other)
		t.Fatal("second server acquired a first-instance pipe")
	}
	client, err := openTunPipe(id)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(client)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, c := tunPipe{h: server, ctx: ctx}, tunPipe{h: client, ctx: ctx}
	if err := s.connect(); err != nil {
		t.Fatal(err)
	}
	var peer uint32
	if err := windows.GetNamedPipeServerProcessId(client, &peer); err != nil || peer != windows.GetCurrentProcessId() {
		t.Fatalf("server PID check: pid=%d err=%v", peer, err)
	}
	if err := windows.GetNamedPipeClientProcessId(server, &peer); err != nil || peer != windows.GetCurrentProcessId() {
		t.Fatalf("client PID check: pid=%d err=%v", peer, err)
	}
	synthetic := bytes.Repeat([]byte("synthetic fixture\n"), 16000)
	written := make(chan error, 1)
	go func() { _, err := s.Write(synthetic); written <- err }()
	actual := make([]byte, len(synthetic))
	_, err = io.ReadFull(c, actual)
	if writeErr := <-written; err != nil || writeErr != nil || !bytes.Equal(actual, synthetic) {
		t.Fatalf("pipe round trip: read=%v write=%v", err, writeErr)
	}
	expires, done := context.WithTimeout(ctx, 20*time.Millisecond)
	defer done()
	var output [1]byte
	if _, err := (tunPipe{h: client, ctx: expires}).Read(output[:]); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pending read was not canceled: %v", err)
	}
	if err := windows.DisconnectNamedPipe(server); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(output[:]); !errors.Is(err, io.EOF) && !errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) {
		t.Fatalf("disconnected read: %v", err)
	}
}

func TestTunNativeReadOnlySystemCalls(t *testing.T) {
	path, err := windows.UTF16PtrFromString(tunNullDevice)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(path, windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	windows.CloseHandle(h)
	if _, err := tunAdapterExists("MihomoLite-test-interface-not-created", 0, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tunRouteState(0); err != nil {
		t.Fatal(err)
	}
}

func TestTunNativeWindowsLayoutAndArgValidation(t *testing.T) {
	var row tunRouteRow
	var table tunRouteTable
	var shell tunShellExecuteInfo
	if unsafe.Sizeof(row) != 104 || unsafe.Offsetof(row.nextHop) != 44 || unsafe.Offsetof(row.metric) != 84 || unsafe.Offsetof(table.first) != 8 || unsafe.Sizeof(shell) != 112 {
		t.Fatal("native TUN structure layout does not match Windows amd64")
	}
	if id, pid, ok := parseTunHelperArgs([]string{"0123456789ab", "1234"}); !ok || id != "0123456789ab" || pid != 1234 {
		t.Fatal("valid session rejected")
	}
	for _, args := range [][]string{{}, {"0123456789ab"}, {"0123456789ab", "0"}, {"0123456789ab", "+2"}, {"0123456789ab", "02"}, {"0123456789ab", "21474836480"}, {"0123456789ab", "1", "extra"}, {"0123456789AB", "1"}, {"../some/path", "1"}} {
		if _, _, ok := parseTunHelperArgs(args); ok {
			t.Fatalf("unexpected accepted launch args: %q", args)
		}
	}
}
