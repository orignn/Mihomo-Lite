//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Drive the real launcher routes without creating an HTTP listener.
func tunLifecycleRequest(t *testing.T, a *Application, method, path, body string, want int) State {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1:17653"+path, strings.NewReader(body))
	r.Header.Set("X-Mihomo-Lite", "1")
	w := httptest.NewRecorder()
	a.Routes().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s status = %d; want %d: %s", method, path, w.Code, want, w.Body)
	}
	var state State
	if want == http.StatusOK || want == http.StatusAccepted {
		if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil {
			t.Fatalf("%s %s returned invalid state: %v", method, path, err)
		}
	}
	return state
}

func tunLifecycleSwitch(t *testing.T, a *Application, body string, want int) State {
	t.Helper()
	return tunLifecycleRequest(t, a, http.MethodPut, "/api/connection-mode", body, want)
}

func TestTunLifecycleSwitchMode(t *testing.T) {
	a, p, _ := connectionPolicyTestApp(t)
	var starts atomic.Int32
	unexpectedStart := errors.New("mode switch must not start a backend")
	a.tunStart = func(context.Context, string, string, []byte) (*tunProcess, error) {
		starts.Add(1)
		return nil, unexpectedStart
	}
	a.connectionPolicy.start = func() error { starts.Add(1); return unexpectedStart }
	if state := tunLifecycleRequest(t, a, http.MethodGet, "/api/state", "", http.StatusOK); state.ConnectionMode != connectionModeSystem || state.Running || state.TunEnabled {
		t.Fatalf("unexpected initial state: %+v", state)
	}
	for _, body := range []string{`{}`, `{"mode":"auto"}`, `{"mode":null}`, `{"mode":"tun","extra":true}`, `{"mode":"tun","mode":"system"}`} {
		tunLifecycleSwitch(t, a, body, http.StatusBadRequest)
	}

	if err := a.begin(); err != nil {
		t.Fatal(err)
	}
	tunLifecycleSwitch(t, a, `{"mode":"tun"}`, http.StatusConflict)
	a.finish(nil)

	connectionPolicyQueue(a)
	if !connectionPolicySnapshot(a).Waiting {
		t.Fatal("fixture failed to schedule a system retry")
	}
	tunLifecycleSwitch(t, a, `{"mode":"tun"}`, http.StatusConflict)
	if !connectionPolicySnapshot(a).Waiting || a.State().ConnectionMode != connectionModeSystem {
		t.Fatal("rejected switch altered the scheduled system retry or connection mode")
	}
	a.cancelConnectionPolicy()

	if state := tunLifecycleSwitch(t, a, `{"mode":"tun"}`, http.StatusOK); state.ConnectionMode != connectionModeTun || state.Running || state.TunEnabled || state.Busy {
		t.Fatalf("selecting TUN must leave it disconnected: %+v", state)
	}
	if state := tunLifecycleSwitch(t, a, `{"mode":"system"}`, http.StatusOK); state.ConnectionMode != connectionModeSystem || state.Running || state.TunEnabled {
		t.Fatalf("selecting system mode must leave it disconnected: %+v", state)
	}
	if _, err := os.Stat(filepath.Join(a.baseDir, "launcher.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("mode selection must not persist settings: %v", err)
	}
	if got := starts.Load(); got != 0 {
		t.Fatalf("mode selection started a backend %d time(s)", got)
	}
	tunLifecycleRequireNoProxyWrites(t, p)
}

func tunLifecycleRequireNoProxyWrites(t *testing.T, p *lifecycleProxy) {
	t.Helper()
	if enable, disable, owned := p.counts(); enable != 0 || disable != 0 || owned {
		t.Fatalf("TUN path touched proxy: enable=%d disable=%d owned=%t", enable, disable, owned)
	}
}

func tunLifecycleWaitOperation(t *testing.T, a *Application) {
	t.Helper()
	a.mu.Lock()
	done := a.operationDone
	a.mu.Unlock()
	if done != nil {
		lifecycleWait(t, done, "TUN operation completed")
	}
}

func TestTunLifecycleManualFakeBackend(t *testing.T) {
	for _, tc := range []struct {
		name    string
		manual  bool
		failure error
	}{
		{"manual_disconnect", true, nil},
		{"unexpected_exit", false, errors.New("synthetic TUN failure")},
		{"unconfirmed_cleanup", true, tunExitError(uint32((tunCleanupAdapterQuery | tunCleanupRoutesPresent).exitCode()))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, p, _ := connectionPolicyTestApp(t) // CrashReconnect is enabled; leave the timer worker off to inspect any queued retry.
			a.config.ConfigName = "Synthetic TUN profile"
			if err := os.MkdirAll(a.dataDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(a.dataDir, "source.yaml"), []byte("rules:\n  - MATCH,DIRECT\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			corePath := filepath.Join(a.baseDir, "runtime", coreExecutable)
			if err := os.MkdirAll(filepath.Dir(corePath), 0o700); err != nil {
				t.Fatal(err)
			}
			// Satisfy the file-presence check without providing executable bytes or a panel.
			if err := os.WriteFile(corePath, []byte("synthetic non-executable"), 0o600); err != nil {
				t.Fatal(err)
			}

			done := make(chan struct{})
			var finishOnce sync.Once
			finishBackend := func() { finishOnce.Do(func() { close(done) }) }
			t.Cleanup(finishBackend)
			var starts, stops, systemStarts atomic.Int32
			a.connectionPolicy.start = func() error {
				systemStarts.Add(1)
				return errors.New("TUN test unexpectedly invoked the system backend")
			}
			a.tunStart = func(ctx context.Context, path, adapter string, raw []byte) (*tunProcess, error) {
				starts.Add(1)
				config, resources, err := unpackTunResourceBundle(raw)
				if ctx.Err() != nil || path != corePath || !tunAdapterPattern.MatchString(adapter) || err != nil || len(resources) != 0 || !strings.Contains(string(config), "MATCH,DIRECT") {
					return nil, errors.New("unexpected inputs to fake TUN backend")
				}
				return &tunProcess{
					// No PID or exec.Cmd: a regression cannot terminate a real process.
					done:   done,
					stop:   func() { stops.Add(1); finishBackend() },
					result: func() error { return tc.failure },
				}, nil
			}

			if state := tunLifecycleSwitch(t, a, `{"mode":"tun"}`, http.StatusOK); !state.CanConnect || state.PanelReady || state.Running || starts.Load() != 0 {
				t.Fatalf("TUN should allow only a subsequent manual start, without a panel: %+v", state)
			}
			tunLifecycleRequest(t, a, http.MethodPost, "/api/connect", "", http.StatusAccepted)
			tunLifecycleWaitOperation(t, a)
			if state := a.State(); !state.Running || !state.TunEnabled || !state.CanDisconnect || state.Busy || state.ProxyEnabled || state.HasPanelURL || state.RunningProfileName != "Synthetic TUN profile" || starts.Load() != 1 {
				t.Fatalf("unexpected fake TUN ready state (starts=%d): %+v", starts.Load(), state)
			}
			tunLifecycleRequireNoProxyWrites(t, p)
			tunLifecycleSwitch(t, a, `{"mode":"system"}`, http.StatusConflict)

			a.mu.Lock()
			sessionDone := a.core.done
			a.mu.Unlock()
			wantStops := int32(0)
			if tc.manual {
				wantStops = 1
				tunLifecycleRequest(t, a, http.MethodPost, "/api/disconnect", "", http.StatusAccepted)
			} else {
				finishBackend()
			}
			lifecycleWait(t, sessionDone, "fake TUN exit processed")
			tunLifecycleWaitOperation(t, a)
			state := a.State()
			if blocked := errors.Is(tc.failure, errTunCleanup); blocked {
				tunLifecycleSwitch(t, a, `{"mode":"system"}`, http.StatusConflict)
				if err := a.requestConnect(); !errors.Is(err, errTunCleanup) {
					t.Fatalf("unexpected connect error after unconfirmed cleanup: %v", err)
				}
				diagnostics := a.connectionDiagnostics(context.Background())
				if diagnostics.Core.Status != "error" || diagnostics.Reason != tc.failure.Error() || len(diagnostics.Actions) != 0 {
					t.Fatalf("unexpected diagnostics after unconfirmed cleanup: %+v", diagnostics)
				}
			}
			if state.Running || state.TunEnabled || state.ProxyEnabled || state.Busy || state.CanConnect == errors.Is(tc.failure, errTunCleanup) || state.ConnectionMode != connectionModeTun {
				t.Fatalf("unexpected post-exit state: %+v", state)
			}
			if tc.failure != nil && state.ConnectionError != tc.failure.Error() || tc.failure == nil && state.ConnectionError != "" {
				t.Fatalf("unexpected post-exit connection error %q", state.ConnectionError)
			}
			a.mu.Lock()
			wanted := a.connectionPolicy.wanted
			policy := a.configuredConnectionPolicyLocked()
			a.mu.Unlock()
			if retry := state.ConnectionRetry; !policy.CrashReconnect || wanted || retry.Active || retry.Waiting || retry.Exhausted || retry.Reason != "" || retry.NextRetryAt != nil || retry.Attempt != 0 {
				t.Fatalf("TUN exit must not retain or schedule auto-reconnect: wanted=%t retry=%+v policy=%+v", wanted, retry, policy)
			}
			if starts.Load() != 1 || stops.Load() != wantStops || systemStarts.Load() != 0 {
				t.Fatalf("backend calls: TUN starts=%d stops=%d; system starts=%d", starts.Load(), stops.Load(), systemStarts.Load())
			}
			tunLifecycleRequireNoProxyWrites(t, p)
		})
	}
}
