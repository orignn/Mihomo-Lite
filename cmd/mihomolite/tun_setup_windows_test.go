//go:build windows

package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTunSetupWorksBeforeImportAndNeverConnects(t *testing.T) {
	a, proxy, _ := connectionPolicyTestApp(t)
	calls := 0
	a.tunRepair = func(context.Context) error { calls++; return nil }
	a.tunStart = func(context.Context, string, string, []byte) (*tunProcess, error) {
		t.Error("setup started the TUN backend")
		return nil, errors.New("unexpected start")
	}
	tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/setup", "", http.StatusConflict)
	s := tunLifecycleSwitch(t, a, `{"mode":"tun"}`, http.StatusOK)
	if s.HasConfig || s.CoreReady || s.PanelReady || !s.CanRepairTun || calls != 0 {
		t.Fatalf("setup must be available without profiles, local runtime or panel and not run on selection: %+v", s)
	}
	for _, path := range []string{"/api/tun/setup?", "/api/tun/setup?path=other"} {
		tunLifecycleRequest(t, a, http.MethodPost, path, "", http.StatusBadRequest)
	}
	for _, body := range []string{`{}`, `{"file":"other"}`, " "} {
		tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/setup", body, http.StatusBadRequest)
	}
	for i := 0; i < 2; i++ {
		a.connectionError = errTunInstall.Error()
		a.lastError = errTunInstall.Error()
		if s = a.State(); !s.TunInstallRequired {
			t.Fatalf("missing TUN install error must set TunInstallRequired: %+v", s)
		}
		if tip := trayStatusTooltip(s); !strings.Contains(tip, "需安装或更新 TUN 组件") {
			t.Fatalf("unexpected tray tooltip for TunInstallRequired: %q", tip)
		}
		tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/setup", "", http.StatusOK)
		s = a.State()
		if !s.CanRepairTun || s.Busy || s.TunSetupRunning || s.TunInstallRequired || s.Running || s.TunEnabled || s.ConnectionError != "" || s.LastError != "" || a.connectionPolicy.wanted {
			t.Fatalf("setup must settle disconnected and clear install error without connection intent: %+v", s)
		}
	}
	if calls != 2 {
		t.Fatalf("repair calls = %d, want exactly two explicit requests", calls)
	}
	entries, err := os.ReadDir(a.baseDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("setup wrote the app runtime: %d entries, %v", len(entries), err)
	}
	tunLifecycleRequireNoProxyWrites(t, proxy)
}

func TestTunSetupBlocksUnsafeAppStates(t *testing.T) {
	for name, set := range map[string]func(*Application){
		"core-even-if-not-ready": func(a *Application) { a.core = &coreSession{} },
		"shutting-down":          func(a *Application) { a.shuttingDown = true },
		"backup-recovery":        func(a *Application) { a.backupRecoveryBlocked = true },
		"cleanup-unconfirmed":    func(a *Application) { a.tunCleanupUnconfirmed = true },
		"cleanup-recheck":        func(a *Application) { a.tunCleanupRechecking = true },
		"retry-intent":           func(a *Application) { a.connectionPolicy.wanted = true },
		"operation":              func(a *Application) { a.operation = true },
	} {
		t.Run(name, func(t *testing.T) {
			a, _, _ := connectionPolicyTestApp(t)
			tunLifecycleSwitch(t, a, `{"mode":"tun"}`, http.StatusOK)
			set(a)
			a.tunRepair = func(context.Context) error { t.Error("setup was not blocked"); return nil }
			if a.State().CanRepairTun {
				t.Fatal("setup was not blocked in state")
			}
			tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/setup", "", http.StatusConflict)
		})
	}
}

func TestTunSetupRetainsOperationThroughNativeSettlement(t *testing.T) {
	a, proxy, _ := connectionPolicyTestApp(t)
	tunLifecycleSwitch(t, a, `{"mode":"tun"}`, http.StatusOK)
	began, canceled, settle := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	defer close(settle)
	a.tunRepair = func(ctx context.Context) error {
		close(began)
		<-ctx.Done()
		close(canceled)
		<-settle
		return errTunSetupCancelled
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17653/api/tun/setup", nil).WithContext(ctx)
	r.Header.Set("X-Mihomo-Lite", "1")
	w := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() { a.Routes().ServeHTTP(w, r); close(finished) }()
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("setup event did not settle")
		}
	}
	wait(began)
	cancel()
	wait(canceled)
	s := a.State()
	if !s.TunSetupRunning || !s.Busy || s.CanRepairTun || s.CanDisconnect {
		t.Fatalf("invalid reserved state: %+v", s)
	}
	tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/setup", "", http.StatusConflict)
	tunLifecycleRequest(t, a, http.MethodPost, "/api/connect", "{}", http.StatusConflict)
	tunLifecycleRequest(t, a, http.MethodGet, "/api/backup", "", http.StatusConflict)
	tunLifecycleSwitch(t, a, `{"mode":"system"}`, http.StatusConflict)
	if a.requestDisconnect() != nil || a.connectionPolicy.disconnectPending {
		t.Fatal("disconnect changed an installation")
	}
	// A separate buffer-free goroutine releases only the synthetic native stage.
	go func() { settle <- struct{}{} }()
	wait(finished)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), errTunSetupCancelled.Error()) {
		t.Fatalf("unexpected cancellation: %d %s", w.Code, w.Body)
	}
	s = a.State()
	if s.Busy || s.TunSetupRunning || !s.CanRepairTun || s.LastError != "" {
		t.Fatalf("setup did not release after native settlement: %+v", s)
	}
	tunLifecycleRequireNoProxyWrites(t, proxy)
}

func TestTunSetupRepairOrderingAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name                                                          string
		bootstrap, initiallyReady, failedVerify, cancel, postMismatch bool
		want                                                          []string
		err                                                           error
	}{
		{name: "both absent", bootstrap: true, want: []string{"bootstrap", "setup", "runtime", "install", "runtime"}},
		{name: "setup alone missing", bootstrap: true, initiallyReady: true, want: []string{"bootstrap", "setup", "runtime"}},
		{name: "runtime alone missing", want: []string{"setup", "runtime", "install", "runtime"}},
		{name: "already verified", initiallyReady: true, want: []string{"setup", "runtime"}},
		{name: "protected setup verification failed", bootstrap: true, failedVerify: true, want: []string{"bootstrap", "setup"}, err: errTunSetupChanged},
		{name: "canceled after first UAC", bootstrap: true, cancel: true, want: []string{"bootstrap"}, err: errTunSetupCancelled},
		{name: "installed runtime did not match", postMismatch: true, want: []string{"setup", "runtime", "install", "runtime"}, err: errTunSetupInstall},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var got []string
			ready := tc.initiallyReady
			err := completeTunRepair(ctx, tc.bootstrap,
				func(context.Context) error {
					got = append(got, "bootstrap")
					if tc.cancel {
						cancel()
					}
					return nil
				},
				func(context.Context) error { got = append(got, "install"); ready = !tc.postMismatch; return nil },
				func() error {
					got = append(got, "setup")
					if tc.failedVerify {
						return errTunSetupChanged
					}
					return nil
				},
				func() bool { got = append(got, "runtime"); return ready })
			if !errors.Is(err, tc.err) || !slices.Equal(got, tc.want) {
				t.Fatalf("repair result = %v %v; want %v %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestTunSetupBootstrapAllowsUnsignedLauncherAndRejectsBadArgs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "unsigned.exe")
	if err := os.WriteFile(path, []byte("synthetic unsigned file"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := readPinnedTunObject(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	// Unsigned launchers are no longer blocked by an Authenticode publisher gate;
	// a pre-cancelled context stops before native UAC elevation.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err = bootstrapProtectedTunSetup(ctx, file, t.TempDir(), tunReleaseManifest{digest: strings.Repeat("a", 64)})
	if !errors.Is(err, errTunSetupCancelled) {
		t.Fatalf("bootstrap result = %v, want %v", err, errTunSetupCancelled)
	}
	for _, args := range [][]string{nil, {path}, {strings.Repeat("a", 64), path}} {
		if code := runTunSetupBootstrap(args); code != tunBootstrapFailed {
			t.Fatal("bootstrap accepted a caller-selected source or extra argument")
		}
	}
}

func TestTunSetupReceiptDeniesDowngradeAndSameVersionReplacement(t *testing.T) {
	m := tunReleaseManifest{Version: "0.6.58", Files: []tunReleaseFile{{Name: tunSetupExe, Size: 1, SHA256: strings.Repeat("a", 64)}}}
	if !admitsTunRelease(tunReleaseManifest{}, m) || !admitsTunRelease(tunReleaseManifest{Version: "0.6.57"}, m) || !admitsTunRelease(m, m) {
		t.Fatal("first install, supported upgrade or matching repair denied")
	}
	if admitsTunRelease(tunReleaseManifest{Version: "0.7.1"}, m) || admitsTunRelease(tunReleaseManifest{Version: "0.6.0058", Files: []tunReleaseFile{{Name: tunSetupExe, Size: 2}}}, m) {
		t.Fatal("downgrade or same-version replacement admitted")
	}
}
