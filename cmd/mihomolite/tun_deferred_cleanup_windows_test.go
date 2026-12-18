package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTunDeferredCleanupEligibility(t *testing.T) {
	id := tunSessionIdentity{adapter: "MihomoLite-123456789abc", luid: 42}
	for _, tc := range []struct {
		name            string
		ready, stopping bool
		status          tunCleanupStatus
		want            bool
	}{
		{"manual adapter only", true, true, tunCleanupAdapterPresent, true},
		{"manual routes only", true, true, tunCleanupRoutesPresent, true},
		{"routes also present", true, true, tunCleanupAdapterPresent | tunCleanupRoutesPresent, true},
		{"unexpected exit", true, false, tunCleanupAdapterPresent, false},
		{"before readiness", false, true, tunCleanupAdapterPresent, false},
		{"query failed", true, true, tunCleanupAdapterPresent | tunCleanupRoutesQuery, false},
		{"core exit unknown", true, true, tunCleanupAdapterPresent | tunCleanupCore, false},
		{"stage unknown", true, true, tunCleanupAdapterPresent | tunCleanupStage, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, proxy, _ := connectionPolicyTestApp(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a.lifecycleContext = ctx
			a.connectionMode = connectionModeTun
			a.tunCleanupProbe = func(tunSessionIdentity) tunNetworkObservation {
				return tunNetworkObservation{status: tunCleanupAdapterPresent}
			}
			exited := make(chan struct{})
			a.core = &coreSession{ready: tc.ready, stopping: tc.stopping, done: make(chan struct{}), tun: &tunProcess{
				identity: id, done: exited, result: func() error { return tunCleanupOutcome{tc.status} },
			}}
			close(exited)
			a.watchTunCore(a.core)
			a.mu.Lock()
			active, locked := a.tunCleanupDeferred == id, a.tunCleanupUnconfirmed
			a.mu.Unlock()
			if active != tc.want || !locked {
				t.Fatalf("observer=%t, locked=%t; want observer=%t and locked", active, locked, tc.want)
			}
			tunLifecycleRequireNoProxyWrites(t, proxy)
		})
	}
}

func TestTunDeferredCleanupRequiresConsecutiveCleanSnapshots(t *testing.T) {
	a, proxy, _ := connectionPolicyTestApp(t)
	id := tunSessionIdentity{adapter: "MihomoLite-123456789abc", luid: 42}
	a.connectionMode, a.tunCleanupUnconfirmed = connectionModeTun, true
	a.tunCleanupTarget, a.tunCleanupDeferred = id, id
	a.connectionError = errTunCleanup.Error()
	a.lastError = a.connectionError
	states := []tunCleanupStatus{tunCleanupAdapterPresent, 0, tunCleanupRoutesQuery, 0, tunCleanupRoutesPresent, 0, 0}
	for i, status := range states {
		a.tunCleanupProbe = func(got tunSessionIdentity) tunNetworkObservation {
			if got != id {
				t.Fatal("wrong observation identity")
			}
			return tunNetworkObservation{status: status}
		}
		wantLocked := i < len(states)-1
		if keep := a.observeDeferredTunCleanup(context.Background(), id); keep != wantLocked || a.tunCleanupUnconfirmed != wantLocked {
			t.Fatalf("unexpected lock after probe %d", i+1)
		}
		if wantLocked && !errors.Is(a.requestConnect(), errTunCleanup) {
			t.Fatalf("probe %d unlocked instead of waiting for conclusive absence", i+1)
		}
	}
	if a.connectionError != "" || a.lastError != "" || a.tunCleanupNote != tunCleanupObserved || a.tunCleanupTarget.valid() || a.tunCleanupDeferred.valid() || a.connectionPolicy.wanted || a.connectionPolicy.waiting || a.connectionPolicy.attempting {
		t.Fatal("deferred success must only clear the cleanup latch and record a diagnostic note")
	}
	tunLifecycleRequireNoProxyWrites(t, proxy)
}

func TestTunDeferredCleanupCancellationAndExhaustionKeepManualCheck(t *testing.T) {
	for _, cancelDuringProbe := range []bool{true, false} {
		name := "observation expires with residual"
		if cancelDuringProbe {
			name = "cancelled while second clean snapshot in flight"
		}
		t.Run(name, func(t *testing.T) {
			a, proxy, _ := connectionPolicyTestApp(t)
			id := tunSessionIdentity{adapter: "MihomoLite-123456789abc", luid: 42}
			a.connectionMode, a.tunCleanupUnconfirmed = connectionModeTun, true
			a.tunCleanupTarget, a.tunCleanupDeferred = id, id
			a.tunCleanupDeferredClean = 1
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			a.tunCleanupProbe = func(tunSessionIdentity) tunNetworkObservation {
				calls++
				if cancelDuringProbe {
					cancel()
					return tunNetworkObservation{}
				}
				return tunNetworkObservation{status: tunCleanupAdapterPresent}
			}
			ticks := make(chan time.Time, 1)
			ticks <- time.Time{}
			close(ticks)
			a.waitDeferredTunCleanup(ctx, id, ticks)
			if calls != 1 || a.tunCleanupDeferred.valid() || a.tunCleanupRechecking || !a.tunCleanupUnconfirmed || a.tunCleanupTarget != id || !a.canRecheckTunCleanupLocked() || !errors.Is(a.requestConnect(), errTunCleanup) {
				t.Fatal("finished observation must keep the lock and allow only the existing explicit recheck")
			}
			tunLifecycleRequireNoProxyWrites(t, proxy)
		})
	}
}
