package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTunCleanupRecheck(t *testing.T) {
	id := tunSessionIdentity{adapter: "MihomoLite-abcdef012345", luid: 0x123456789abcdef0}
	a, proxy, _ := connectionPolicyTestApp(t)
	a.connectionMode = connectionModeTun
	outcome := tunExitError(uint32(tunCleanupAdapterPresent.exitCode()))
	done := make(chan struct{})
	session := &coreSession{ready: true, stopping: true, done: make(chan struct{}), tun: &tunProcess{
		identity: id, done: done, result: func() error { return outcome },
	}}
	a.core = session
	close(done)
	a.watchTunCore(session)

	attempts := 0
	const syntheticName = "Synthetic Adapter <not HTML>"
	a.tunMatchProbe = func(got tunSessionIdentity, otherTun bool) (tunAdapterMatch, error) {
		if got != id || otherTun {
			t.Fatal("diagnostic used an identity other than the exact ended session")
		}
		return matchTunAdapter(id, syntheticName, id.luid, false), nil
	}
	a.tunCleanupProbe = func(got tunSessionIdentity) tunNetworkObservation {
		attempts++
		if got != id {
			t.Fatalf("probe got identity %+v, expected %+v", got, id)
		}
		switch attempts {
		case 1:
			return tunNetworkObservation{status: tunCleanupAdapterPresent, match: matchTunAdapter(id, syntheticName, id.luid, false)}
		case 2:
			return tunNetworkObservation{status: tunCleanupRoutesQuery}
		default:
			return tunNetworkObservation{}
		}
	}
	if d := a.connectionDiagnostics(context.Background()); len(d.Actions) != 1 || d.Actions[0].ID != "recheck-tun-cleanup" || !strings.Contains(d.Reason, "停止后补充查询 · 匹配网卡：「"+syntheticName+"」；命中方式：Windows 接口 ID（LUID）") {
		t.Fatalf("eligible cleanup or identity match not offered: %+v", d)
	}
	// A read-only GET can report fresh disappearance but cannot release the lock.
	a.tunMatchProbe = func(tunSessionIdentity, bool) (tunAdapterMatch, error) { return tunAdapterMatch{}, nil }
	if d := a.connectionDiagnostics(context.Background()); !strings.Contains(d.Reason, "补充查询已看不到匹配网卡") || !errors.Is(a.requestConnect(), errTunCleanup) {
		t.Fatalf("diagnostic GET must never unlock: %+v", d)
	}
	a.tunMatchProbe = func(tunSessionIdentity, bool) (tunAdapterMatch, error) {
		return tunAdapterMatch{}, errors.New("mock failure")
	}
	if d := a.connectionDiagnostics(context.Background()); !strings.Contains(d.Reason, "补充读取 Windows 网卡清单失败") || !errors.Is(a.requestConnect(), errTunCleanup) {
		t.Fatalf("diagnostic GET query failure must never unlock: %+v", d)
	}
	for _, req := range []struct{ suffix, body string }{{"?luid=1", ""}, {"", `{"adapter":"another"}`}} {
		tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/recheck-cleanup"+req.suffix, req.body, http.StatusBadRequest)
	}
	if attempts != 0 {
		t.Fatal("injected identity triggered a probe")
	}
	for _, detail := range []string{"本次复查时仍检测到本次 TUN 虚拟网卡", "Windows 路由查询失败", tunCleanupRechecked} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17653/api/tun/recheck-cleanup", nil)
		r.Header.Set("X-Mihomo-Lite", "1")
		w := httptest.NewRecorder()
		a.Routes().ServeHTTP(w, r)
		var d connectionDiagnostics
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &d) != nil || !strings.Contains(d.Reason, detail) {
			t.Fatalf("expected %q: HTTP %d: %s", detail, w.Code, w.Body.String())
		}
		refresh := a.connectionDiagnostics(context.Background())
		wantName := attempts == 1
		if strings.Contains(d.Reason, syntheticName) != wantName || strings.Contains(refresh.Reason, syntheticName) != wantName || strings.Contains(a.connectionError, syntheticName) || strings.Contains(a.lastError, syntheticName) {
			t.Fatalf("stale or leaked adapter identity after explicit recheck: %+v / %+v", d, refresh)
		}
		if detail != tunCleanupRechecked && (d.Core.Status != "error" || len(d.Actions) != 1 || !errors.Is(a.requestConnect(), errTunCleanup)) {
			t.Fatalf("uncertain result must keep latch: %+v", d)
		}
	}
	if d := a.connectionDiagnostics(context.Background()); d.Reason != tunCleanupRechecked || d.Core.Status != "ok" || len(d.Actions) != 0 {
		t.Fatalf("successful result must survive a diagnostics refresh: %+v", d)
	}
	if a.tunCleanupUnconfirmed || a.tunCleanupTarget.valid() || a.State().Running || a.connectionPolicy.wanted || a.connectionPolicy.waiting || a.connectionPolicy.attempting {
		t.Fatal("recheck must only clear the lock; no connection intent or remaining target")
	}
	tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/recheck-cleanup", "", http.StatusConflict)
	if attempts != 3 {
		t.Fatalf("expected 3 explicit probe attempts, got %d", attempts)
	}
	tunLifecycleRequireNoProxyWrites(t, proxy)
}

func TestTunCleanupRecheckIneligible(t *testing.T) {
	id := tunSessionIdentity{adapter: "MihomoLite-abcdef012345", luid: 42}
	for _, tc := range []struct {
		name    string
		ready   bool
		id      tunSessionIdentity
		outcome error
	}{
		{"core unknown", true, id, tunCleanupOutcome{tunCleanupCore | tunCleanupAdapterPresent}},
		{"stage unknown", true, id, tunCleanupOutcome{tunCleanupStage | tunCleanupRoutesQuery}},
		{"helper unknown", true, id, tunExitError(0xffff)},
		{"never ready", false, id, tunCleanupOutcome{tunCleanupAdapterPresent}},
		{"identity missing", true, tunSessionIdentity{}, tunCleanupOutcome{tunCleanupAdapterPresent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, proxy, _ := connectionPolicyTestApp(t)
			a.connectionMode = connectionModeTun
			a.tunCleanupProbe = func(tunSessionIdentity) tunNetworkObservation {
				t.Fatal("ineligible result triggered read-only probe")
				return tunNetworkObservation{}
			}
			done := make(chan struct{})
			session := &coreSession{ready: tc.ready, done: make(chan struct{}), tun: &tunProcess{
				identity: tc.id, done: done, result: func() error { return tc.outcome },
			}}
			a.core = session
			close(done)
			a.watchTunCore(session)
			if d := a.connectionDiagnostics(context.Background()); len(d.Actions) != 0 || d.Core.Status != "error" {
				t.Fatalf("unexpected diagnostics: %+v", d)
			}
			tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/recheck-cleanup", "", http.StatusConflict)
			if !errors.Is(a.requestConnect(), errTunCleanup) {
				t.Fatal("expected unresolved cleanup to block connection")
			}
			tunLifecycleRequireNoProxyWrites(t, proxy)
		})
	}
}

func TestTunCleanupRecheckConcurrentAndCancelled(t *testing.T) {
	a, proxy, _ := connectionPolicyTestApp(t)
	a.connectionMode = connectionModeTun
	a.tunCleanupUnconfirmed = true
	a.tunCleanupTarget = tunSessionIdentity{adapter: "MihomoLite-abcdef012345", luid: 42}
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a.tunCleanupProbe = func(tunSessionIdentity) tunNetworkObservation {
		close(started)
		<-release
		return tunNetworkObservation{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:17653/api/tun/recheck-cleanup", nil).WithContext(ctx)
	r.Header.Set("X-Mihomo-Lite", "1")
	w := httptest.NewRecorder()
	go func() { defer close(finished); a.Routes().ServeHTTP(w, r) }()
	defer func() {
		close(release)
		lifecycleWait(t, finished, "cancelled TUN recheck finished")
		if w.Code != http.StatusConflict || !errors.Is(a.requestConnect(), errTunCleanup) {
			t.Fatalf("cancelled recheck cleared the lock (HTTP %d)", w.Code)
		}
		tunLifecycleRequireNoProxyWrites(t, proxy)
	}()
	lifecycleWait(t, started, "TUN recheck reached read-only probe")
	tunLifecycleRequest(t, a, http.MethodPost, "/api/tun/recheck-cleanup", "", http.StatusConflict)
	cancel()
}

func TestTunReadyIdentityFrame(t *testing.T) {
	const luid uint64 = 0xfedcba9876543210
	valid := encodeTunReady(123, luid)
	pid, got, ok := decodeTunReady(valid)
	if !ok || pid != 123 || got != luid {
		t.Fatalf("unexpected ready frame: %d %x %t", pid, got, ok)
	}
	valid[0]++
	for _, frame := range [][tunReadySize]byte{valid, encodeTunReady(0, luid), encodeTunReady(123, 0)} {
		if _, _, ok := decodeTunReady(frame); ok {
			t.Fatal("invalid frame accepted")
		}
	}
}
