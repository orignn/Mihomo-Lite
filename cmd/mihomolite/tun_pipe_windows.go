package main

import (
	"context"
	"errors"
	"io"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const tunPipePrefix = `\\.\pipe\MihomoLite-TUN-v1-`

type tunPipe struct {
	h   windows.Handle
	ctx context.Context
}

func createTunPipe(id string) (windows.Handle, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return 0, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return 0, err
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	name, err := windows.UTF16PtrFromString(tunPipePrefix + id)
	if err != nil {
		return 0, err
	}
	return windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE, windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 65536, 65536, 0, &sa)
}

func openTunPipe(id string) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(tunPipePrefix + id)
	if err != nil {
		return 0, err
	}
	// The medium-integrity server must not be able to impersonate the admin.
	return windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
}

func (p tunPipe) waitIO(start func(*windows.Overlapped, *uint32) error) (uint32, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(event)
	ov := &windows.Overlapped{HEvent: event}
	var n uint32
	var pinned runtime.Pinner
	pinned.Pin(ov)
	pinned.Pin(&n)
	defer pinned.Unpin()
	if err := start(ov, &n); !errors.Is(err, windows.ERROR_IO_PENDING) {
		return n, err
	}
	for {
		if err := p.ctx.Err(); err != nil {
			_ = windows.CancelIoEx(p.h, ov)
			_ = windows.GetOverlappedResult(p.h, ov, &n, true)
			return 0, err
		}
		status, err := windows.WaitForSingleObject(event, 100)
		if err != nil {
			_ = windows.CancelIoEx(p.h, ov)
			_ = windows.GetOverlappedResult(p.h, ov, &n, true)
			return 0, err
		}
		if status == windows.WAIT_OBJECT_0 {
			err := windows.GetOverlappedResult(p.h, ov, &n, false)
			return n, err
		}
	}
}

func (p tunPipe) connect() error {
	_, err := p.waitIO(func(ov *windows.Overlapped, _ *uint32) error { return windows.ConnectNamedPipe(p.h, ov) })
	if errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return nil
	}
	return err
}

func (p tunPipe) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	var pinned runtime.Pinner
	pinned.Pin(&b[0])
	defer pinned.Unpin()
	n, err := p.waitIO(func(ov *windows.Overlapped, n *uint32) error { return windows.ReadFile(p.h, b, n, ov) })
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA) {
		err = io.EOF
	}
	return int(n), err
}

func (p tunPipe) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	var pinned runtime.Pinner
	pinned.Pin(&b[0])
	defer pinned.Unpin()
	n, err := p.waitIO(func(ov *windows.Overlapped, n *uint32) error { return windows.WriteFile(p.h, b, n, ov) })
	if err == nil && int(n) != len(b) {
		err = io.ErrShortWrite
	}
	return int(n), err
}

func validTunSessionID(id string) bool {
	if len(id) != 12 {
		return false
	}
	for _, c := range id {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func parseTunHelperArgs(args []string) (string, uint32, bool) {
	if len(args) != 2 || !validTunSessionID(args[0]) {
		return "", 0, false
	}
	pid, err := strconv.ParseUint(args[1], 10, 32)
	return args[0], uint32(pid), err == nil && pid != 0 && strconv.FormatUint(pid, 10) == args[1]
}

// The client trusts only a live local pipe server for this desktop and the
// same user, running non-elevated. The launcher also checks the client PID
// against the process handle returned by ShellExecuteEx before sending YAML.
func authenticateTunParent(pipe windows.Handle, expected uint32) (windows.Handle, error) {
	errPeer := errors.New("TUN 启动器身份验证失败")
	var server, parentSession, helperSession uint32
	if windows.GetNamedPipeServerProcessId(pipe, &server) != nil || server != expected ||
		windows.ProcessIdToSessionId(server, &parentSession) != nil || windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &helperSession) != nil || parentSession != helperSession || helperSession == 0 {
		return 0, errPeer
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, server)
	if err != nil {
		return 0, errPeer
	}
	var token windows.Token
	fail := func() (windows.Handle, error) { _ = windows.CloseHandle(process); return 0, errPeer }
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return fail()
	}
	defer token.Close()
	parent, err := token.GetTokenUser()
	if err != nil {
		return fail()
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !parent.User.Sid.Equals(self.User.Sid) || token.IsElevated() {
		return fail()
	}
	status, err := windows.WaitForSingleObject(process, 0)
	if err != nil || status != uint32(windows.WAIT_TIMEOUT) {
		return fail()
	}
	return process, nil
}
