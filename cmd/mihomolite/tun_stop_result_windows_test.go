package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTunStopMetadataCleanupRoundTrip(t *testing.T) {
	for status := tunCleanupStatus(1); status <= tunCleanupMask; status++ {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("status-%02x/force-%t", status, force), func(t *testing.T) {
				code := uint32(applyTunExitMetadata(status.exitCode(), force))
				if got := tunCleanupFromExit(code); got != status {
					t.Fatalf("cleanup changed: got %x, want %x", got, status)
				}
				err := tunExitError(code)
				var cleanup tunCleanupOutcome
				var metadata tunExitMetadataOutcome
				if !errors.Is(err, errTunCleanup) || !errors.As(err, &cleanup) || cleanup.status != status {
					t.Fatalf("cleanup classification or error chain lost: %v", err)
				}
				if errors.As(err, &metadata) != force || force && !metadata.forceAttempted {
					t.Fatalf("force-attempt metadata lost: %v", err)
				}
				wantRecheck := status&^tunCleanupNetworkMask == 0
				if canRecheckTunNetwork(err) != wantRecheck {
					t.Fatalf("metadata changed recheck eligibility: status %x, err %v", status, err)
				}
				if !strings.Contains(err.Error(), status.detail()) || force && !strings.Contains(err.Error(), "不等于强停完成") {
					t.Fatalf("cleanup detail or attempt-only wording missing: %v", err)
				}
			})
		}
	}
}

func TestTunStopMetadataLegacyAndUnknownResults(t *testing.T) {
	for _, base := range []uint32{0, tunExitFailed, tunExitProfile, tunExitConflict, tunExitNotReady, tunExitCore, tunExitTrust, tunExitForced} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("known-%x/force-%t", base, force), func(t *testing.T) {
				code := uint32(applyTunExitMetadata(int(base), force))
				err := tunExitError(code)
				if (err == nil) != (base == 0 && !force) || errors.Is(err, errTunCleanup) || canRecheckTunNetwork(err) {
					t.Fatalf("known result classification changed: code %x, err %v", code, err)
				}
				var metadata tunExitMetadataOutcome
				if errors.As(err, &metadata) != force || force && !metadata.forceAttempted {
					t.Fatalf("known result lost metadata: code %x, err %v", code, err)
				}
			})
		}
	}
	for _, base := range []uint32{6, 9, tunCleanupExitBase, 0x80, 0x80 | uint32(tunCleanupAdapterPresent.exitCode()), 0x200, 0x200 | uint32(tunCleanupAdapterPresent.exitCode()), 0xc0000005, 0xc0000135} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("unknown-%x/force-%t", base, force), func(t *testing.T) {
				code := uint32(applyTunExitMetadata(int(base), force))
				err := tunExitError(code)
				var cleanup tunCleanupOutcome
				var metadata tunExitMetadataOutcome
				if tunCleanupFromExit(code) != 0 || !errors.Is(err, errTunCleanup) || errors.As(err, &cleanup) || errors.As(err, &metadata) || canRecheckTunNetwork(err) {
					t.Fatalf("unknown result was trusted or enabled recheck: code %x, err %v", code, err)
				}
			})
		}
	}
}

func TestTunStopMetadataDeferredFinalization(t *testing.T) {
	for _, base := range []int{0, tunExitForced, tunExitCore, tunExitFailed, tunCleanupCore.exitCode(), tunCleanupAdapterPresent.exitCode(), (tunCleanupAdapterPresent | tunCleanupRoutesQuery).exitCode()} {
		for _, stageFailed := range []bool{false, true} {
			for _, force := range []bool{false, true} {
				t.Run(fmt.Sprintf("base-%x/stage-%t/force-%t", base, stageFailed, force), func(t *testing.T) {
					// Model the production named return and registration order. No
					// mutex, console, Job, real process, network or stage is created.
					code := func() (result int) {
						attempt := false
						defer func() { result = applyTunExitMetadata(result, attempt) }()
						defer func() {
							if stageFailed {
								result = tunStageCleanupExit(result)
							}
						}()
						attempt = force
						return base
					}()
					want := base
					if stageFailed {
						want = (tunCleanupFromExit(uint32(base)) | tunCleanupStage).exitCode()
					}
					want = applyTunExitMetadata(want, force)
					if code != want {
						t.Fatalf("late metadata or stage result lost: got %x, want %x", code, want)
					}
					if stageFailed && canRecheckTunNetwork(tunExitError(uint32(code))) {
						t.Fatal("stage failure became recheck eligible")
					}
				})
			}
		}
	}
	flagged := applyTunExitMetadata(tunCleanupAdapterPresent.exitCode(), true)
	if got := tunStageCleanupExit(flagged); got != (tunCleanupAdapterPresent|tunCleanupStage).exitCode()|tunExitForceAttempted {
		t.Fatalf("already encoded metadata was lost during stage cleanup: %x", got)
	}
}

func TestTunStopMetadataLifecycleEligibility(t *testing.T) {
	id := tunSessionIdentity{adapter: "MihomoLite-123456789abc", luid: 42}
	for _, tc := range []struct {
		name                string
		base                uint32
		ready, stopping     bool
		locked, recheck, bg bool
	}{
		{"manual adapter", uint32(tunCleanupAdapterPresent.exitCode()), true, true, true, true, true},
		{"unexpected adapter", uint32(tunCleanupAdapterPresent.exitCode()), true, false, true, true, false},
		{"before ready", uint32(tunCleanupAdapterPresent.exitCode()), false, true, true, false, false},
		{"adapter and routes", uint32((tunCleanupAdapterPresent | tunCleanupRoutesPresent).exitCode()), true, true, true, true, true},
		{"adapter and query error", uint32((tunCleanupAdapterPresent | tunCleanupRoutesQuery).exitCode()), true, true, true, true, false},
		{"core not confirmed", uint32((tunCleanupAdapterPresent | tunCleanupCore).exitCode()), true, true, true, false, false},
		{"stage not confirmed", uint32((tunCleanupAdapterPresent | tunCleanupStage).exitCode()), true, true, true, false, false},
		{"unknown flag", 0x200 | uint32(tunCleanupAdapterPresent.exitCode()), true, true, true, false, false},
		{"known clean", 0, true, true, false, false, false},
		{"legacy forced clean", tunExitForced, true, true, false, false, false},
	} {
		for _, force := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/force-%t", tc.name, force), func(t *testing.T) {
				a, proxy, _ := connectionPolicyTestApp(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				a.lifecycleContext = ctx
				a.connectionMode = connectionModeTun
				a.tunCleanupProbe = func(got tunSessionIdentity) tunNetworkObservation {
					if got != id {
						t.Fatal("background observation used another identity")
					}
					return tunNetworkObservation{status: tunCleanupAdapterPresent}
				}
				a.tunMatchProbe = func(tunSessionIdentity, bool) (tunAdapterMatch, error) { return tunAdapterMatch{}, nil }
				result := tunExitError(uint32(applyTunExitMetadata(int(tc.base), force)))
				exited := make(chan struct{})
				session := &coreSession{ready: tc.ready, stopping: tc.stopping, done: make(chan struct{}), tun: &tunProcess{identity: id, done: exited, result: func() error { return result }}}
				a.core = session
				close(exited)
				a.watchTunCore(session)
				a.mu.Lock()
				locked, recheck, background := a.tunCleanupUnconfirmed, a.canRecheckTunCleanupLocked(), a.tunCleanupDeferred == id
				a.mu.Unlock()
				if locked != tc.locked || recheck != tc.recheck || background != tc.bg {
					t.Fatalf("lock=%t recheck=%t background=%t; want %t %t %t", locked, recheck, background, tc.locked, tc.recheck, tc.bg)
				}
				st := a.State()
				if st.TunCleanupPending != (tc.locked && tc.bg) || st.TunCleanupBlocked != (tc.locked && !tc.bg) {
					t.Fatalf("state cleanup flags pending=%t blocked=%t; want %t %t", st.TunCleanupPending, st.TunCleanupBlocked, tc.locked && tc.bg, tc.locked && !tc.bg)
				}
				if a.connectionPolicy.wanted || a.connectionPolicy.waiting || a.connectionPolicy.attempting {
					t.Fatal("exit diagnostics created connection intent")
				}
				if tc.locked && !errors.Is(a.requestConnect(), errTunCleanup) {
					t.Fatal("metadata unlocked an uncertain cleanup")
				}
				d := a.connectionDiagnostics(ctx)
				wantActions := 0
				if tc.recheck {
					wantActions = 1
				}
				if len(d.Actions) != wantActions || wantActions == 1 && d.Actions[0].ID != "recheck-tun-cleanup" {
					t.Fatalf("unexpected diagnostics action: %+v", d.Actions)
				}
				tunLifecycleRequireNoProxyWrites(t, proxy)
			})
		}
	}
}

func TestTunStopMetadataObservationKeepsConsecutiveCleanRule(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force-%t", force), func(t *testing.T) {
			a, proxy, _ := connectionPolicyTestApp(t)
			id := tunSessionIdentity{adapter: "MihomoLite-123456789abc", luid: 42}
			a.connectionMode = connectionModeTun
			a.lifecycleContext = nil
			result := tunExitError(uint32(applyTunExitMetadata(tunCleanupAdapterPresent.exitCode(), force)))
			exited := make(chan struct{})
			session := &coreSession{ready: true, stopping: true, done: make(chan struct{}), tun: &tunProcess{identity: id, done: exited, result: func() error { return result }}}
			a.core = session
			close(exited)
			a.watchTunCore(session)
			// With no lifecycleContext the production observer does not start.
			// Drive the existing read-only observation function synchronously.
			a.tunCleanupDeferred = id
			states := []tunCleanupStatus{0, tunCleanupRoutesQuery, 0, tunCleanupRoutesPresent, 0, 0}
			for index, status := range states {
				a.tunCleanupProbe = func(got tunSessionIdentity) tunNetworkObservation {
					if got != id {
						t.Fatal("wrong cleanup identity")
					}
					return tunNetworkObservation{status: status}
				}
				wantLocked := index < len(states)-1
				if keep := a.observeDeferredTunCleanup(context.Background(), id); keep != wantLocked || a.tunCleanupUnconfirmed != wantLocked {
					t.Fatalf("consecutive-clean rule changed at snapshot %d", index+1)
				}
			}
			if a.State().Running || a.connectionPolicy.wanted || a.connectionPolicy.waiting || a.connectionPolicy.attempting || a.tunCleanupTarget.valid() {
				t.Fatal("clean snapshots reconnected or retained the old identity")
			}
			tunLifecycleRequireNoProxyWrites(t, proxy)
		})
	}
	if tunGracefulStopMillis != 3000 || tunForcedStopMillis != 1600 || tunNetworkCleanupWait != 10*time.Second || tunHelperCleanupWait != 24*time.Second || tunDeferredCleanupWait != 90*time.Second {
		t.Fatal("diagnostics must not change stop or cleanup deadlines")
	}
}
