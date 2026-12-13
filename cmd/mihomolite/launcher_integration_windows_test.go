//go:build windows && isolatedtest

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const launcherIntegrationGate = "MIHOMOLITE_TEST_ISOLATED_LAUNCHER"

type launcherTestFixture struct {
	cmd           *exec.Cmd
	done          chan struct{}
	waitErr       error
	url, dir, exe string
	client        *http.Client
}

func startIsolatedTestLauncher(t *testing.T, cliSilent bool) *launcherTestFixture {
	t.Helper()
	return startLauncherFixture(t, cliSilent, false, append(os.Environ(), "MIHOMOLITE_NO_BROWSER=1", "MIHOMOLITE_NO_PAUSE=1"))
}

func startLauncherFixture(t *testing.T, cliSilent, rememberedSilent bool, env []string) *launcherTestFixture {
	t.Helper()
	exe := p0p1RequireIsolatedLauncher(t)
	mutex, err := windows.OpenMutex(windows.SYNCHRONIZE, false, instanceObjectName("SingleInstance"))
	if err == nil {
		windows.CloseHandle(mutex)
		t.Skip("this isolated namespace already has an instance; will not disturb it")
	}
	if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		t.Fatalf("cannot positively rule out an existing isolated mutex: %v", err)
	}
	// Retain the isolated profile and logs: the browser can still close its
	// profile asynchronously after our launcher process has exited.
	base := filepath.Join(draftTestWorkspace(t), ".cache", "tests", "isolated-launcher")
	if err := checkBackupPath(base); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "run-")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkBackupPath(dir); err != nil {
		t.Fatal(err)
	}
	t.Logf("owned launcher artifacts: %s", dir)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := listener.Addr().(*net.TCPAddr)
	listener.Close()
	if listen.Port == 17653 {
		t.Fatal("fixture must not bind the daily launcher's default port")
	}
	// Settings includes a ports member, so the legacy Listen value alone
	// does not select the port. Explicitly pin it rather than falling back.
	settings, err := json.Marshal(Settings{
		Listen: listen.String(), SilentStart: rememberedSilent,
		Ports: PortSettings{Web: PortOption{Mode: "fixed", Port: listen.Port}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "launcher.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--dir", dir}
	if cliSilent {
		args = append(args, "--silent")
	}
	cmd := exec.Command(exe, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Dir, cmd.Env, cmd.SysProcAttr = dir, env, hiddenProcessAttrs()
	f := &launcherTestFixture{cmd: cmd, done: make(chan struct{}), url: "http://" + listen.String(), dir: dir, exe: exe, client: &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: time.Second}}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { f.waitErr = cmd.Wait(); close(f.done) }()
	t.Cleanup(func() {
		f.client.CloseIdleConnections()
		select {
		case <-f.done:
			return
		default:
		}
		if hwnd := trayTestWindowFor(cmd.Process.Pid); hwnd != 0 {
			trayPost(hwnd, 0x0111, uintptr(trayCommandQuit))
		}
		select {
		case <-f.done:
		case <-time.After(20 * time.Second):
			t.Error("owned isolated fixture did not exit on tray Quit")
			_ = cmd.Process.Kill() // Failure cleanup of the exec-owned test process only.
			<-f.done
		}
	})
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, err := f.probeState()
		hwnd := trayTestWindowFor(cmd.Process.Pid)
		if err == nil && state.Version == AppVersion && hwnd != 0 {
			return f
		}
		select {
		case <-f.done:
			f.reportStartupLog(t)
			t.Fatalf("isolated launcher exited before readiness: %v (HTTP: %v, version: %q, tray: %#x, stderr: %q)", f.waitErr, err, state.Version, hwnd, stderr.String())
		case <-deadline.C:
			f.reportStartupLog(t)
			t.Fatalf("isolated launcher not ready (HTTP: %v, version: %q, tray: %#x)", err, state.Version, hwnd)
		case <-ticker.C:
		}
	}
}

func (f *launcherTestFixture) reportStartupLog(t *testing.T) {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(f.dir, "logs", "launcher-*.log"))
	for _, path := range paths {
		// The owned fixture contains only generated, empty settings.
		if content, err := os.ReadFile(path); err == nil {
			t.Logf("isolated launcher log:\n%s", content)
		}
	}
}

func (f *launcherTestFixture) state() State {
	state, _ := f.probeState()
	return state
}

func (f *launcherTestFixture) probeState() (State, error) {
	resp, err := f.client.Get(f.url + "/api/state")
	if err != nil {
		return State{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return State{}, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	var state State
	err = json.NewDecoder(resp.Body).Decode(&state)
	return state, err
}

func (f *launcherTestFixture) request(t *testing.T, method, path, body string) {
	t.Helper()
	req, err := http.NewRequest(method, f.url+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Mihomo-Lite", "1")
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		content, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, content)
	}
}

func (f *launcherTestFixture) waitExit(t *testing.T) {
	t.Helper()
	select {
	case <-f.done:
		if f.waitErr != nil {
			t.Fatal(f.waitErr)
		}
	case <-time.After(18 * time.Second):
		t.Fatal("launcher did not exit gracefully")
	}
}

func (f *launcherTestFixture) assertNoConsoleHelper(t *testing.T) {
	t.Helper()
	pid := f.cmd.Process.Pid
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snapshot, &entry); err != nil {
		t.Fatal(err)
	}
	for {
		if entry.ParentProcessID == uint32(pid) && strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(f.exe)) {
			t.Fatalf("launcher started an extra copy of itself (child PID %d)", entry.ProcessID)
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				t.Fatal(err)
			}
			return
		}
	}
}
