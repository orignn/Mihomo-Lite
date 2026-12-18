package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTunCleanupObservations(t *testing.T) {
	broken := errors.New("synthetic Windows error")
	for _, tt := range []struct {
		name       string
		adapter    bool
		routes     bool
		adapterErr error
		routesErr  error
		want       tunCleanupStatus
	}{
		{name: "both absent"},
		{name: "adapter remains", adapter: true, want: tunCleanupAdapterPresent},
		{name: "route remains", routes: true, want: tunCleanupRoutesPresent},
		{name: "both remain", adapter: true, routes: true, want: tunCleanupAdapterPresent | tunCleanupRoutesPresent},
		{name: "route checked despite adapter error", routes: true, adapterErr: broken, want: tunCleanupAdapterQuery | tunCleanupRoutesPresent},
		{name: "adapter checked despite route error", adapter: true, routesErr: broken, want: tunCleanupAdapterPresent | tunCleanupRoutesQuery},
		{name: "both unavailable", adapterErr: broken, routesErr: broken, want: tunCleanupAdapterQuery | tunCleanupRoutesQuery},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := tunNetworkCleanupStatus(func() (bool, error) { return tt.adapter, tt.adapterErr }, func() (bool, error) { return tt.routes, tt.routesErr })
			if got != tt.want {
				t.Fatalf("cleanup status: got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestTunCleanupWait(t *testing.T) {
	const oldDeadline = 2800 * time.Millisecond
	for _, tt := range []struct {
		name       string
		delay      time.Duration
		initial    tunCleanupStatus
		want       tunCleanupStatus
		atDeadline bool
	}{
		{name: "already clear"},
		{name: "Windows removes adapter later than old deadline", delay: 4 * time.Second, initial: tunCleanupAdapterPresent | tunCleanupRoutesPresent},
		{name: "transient query error recovers", delay: 4 * time.Second, initial: tunCleanupAdapterQuery | tunCleanupRoutesQuery},
		{name: "adapter remains at deadline", delay: 20 * time.Second, initial: tunCleanupAdapterPresent, want: tunCleanupAdapterPresent, atDeadline: true},
		{name: "route remains and adapter query fails", delay: 20 * time.Second, initial: tunCleanupRoutesPresent | tunCleanupAdapterQuery, want: tunCleanupRoutesPresent | tunCleanupAdapterQuery, atDeadline: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var elapsed time.Duration
			probes := 0
			got := waitTunNetworkCleanup(func() tunCleanupStatus {
				probes++
				if elapsed < tt.delay {
					return tt.initial
				}
				return 0
			}, func() time.Time { return time.Unix(0, int64(elapsed)) }, func(d time.Duration) {
				if d <= 0 || d > tunCleanupPoll || elapsed+d > tunNetworkCleanupWait {
					t.Fatalf("invalid poll delay at %s: %s", elapsed, d)
				}
				elapsed += d
			})
			if got != tt.want || tt.atDeadline && elapsed != tunNetworkCleanupWait || !tt.atDeadline && elapsed >= tunNetworkCleanupWait {
				t.Fatalf("status %v after %s, want %v, deadline=%t", got, elapsed, tt.want, tt.atDeadline)
			}
			if tt.delay == 0 && (probes != 1 || elapsed != 0) || tt.delay > 0 && elapsed <= oldDeadline {
				t.Fatalf("unexpected early result: %d probes after %s", probes, elapsed)
			}
		})
	}
	if tunHelperCleanupWait <= tunCloseConnectionsTimeout+tunDisableTimeout+time.Duration(tunGracefulStopMillis+tunForcedStopMillis)*time.Millisecond+tunNetworkCleanupWait {
		t.Fatal("launcher timeout must leave margin beyond the helper's cleanup waits")
	}
}

func TestTunCleanupFallbackRemovalPacingAndVerification(t *testing.T) {
	t.Run("fast natural cleanup never invokes fallback removal", func(t *testing.T) {
		var elapsed time.Duration
		removals := 0
		got := waitTunNetworkCleanupWithFallback(
			func() tunCleanupStatus {
				if elapsed < 700*time.Millisecond {
					return tunCleanupAdapterPresent
				}
				return 0
			},
			func() { removals++ },
			func() time.Time { return time.Unix(0, int64(elapsed)) },
			func(d time.Duration) { elapsed += d },
		)
		if got != 0 || removals != 0 {
			t.Fatalf("fast cleanup: status=%v removals=%d, want 0 and 0", got, removals)
		}
	})

	t.Run("lingering adapter triggers fallback at first threshold and clears after probe confirms", func(t *testing.T) {
		var elapsed time.Duration
		var removalTimes []time.Duration
		removed := false
		got := waitTunNetworkCleanupWithFallback(
			func() tunCleanupStatus {
				if removed {
					return 0
				}
				return tunCleanupAdapterPresent
			},
			func() {
				removalTimes = append(removalTimes, elapsed)
				removed = true
			},
			func() time.Time { return time.Unix(0, int64(elapsed)) },
			func(d time.Duration) { elapsed += d },
		)
		if got != 0 || len(removalTimes) != 1 || removalTimes[0] != tunAdapterFallbackFirst {
			t.Fatalf("fallback clear: status=%v times=%v", got, removalTimes)
		}
	})

	t.Run("persistent adapter triggers at most two fallback attempts and stays locked when probe fails to clear", func(t *testing.T) {
		var elapsed time.Duration
		var removalTimes []time.Duration
		got := waitTunNetworkCleanupWithFallback(
			func() tunCleanupStatus { return tunCleanupAdapterPresent },
			func() { removalTimes = append(removalTimes, elapsed) },
			func() time.Time { return time.Unix(0, int64(elapsed)) },
			func(d time.Duration) { elapsed += d },
		)
		if got != tunCleanupAdapterPresent || len(removalTimes) != 2 || removalTimes[0] != tunAdapterFallbackFirst || removalTimes[1] != tunAdapterFallbackRetry {
			t.Fatalf("persistent fallback: status=%v times=%v", got, removalTimes)
		}
	})

	t.Run("route-only or query-error never invokes adapter removal", func(t *testing.T) {
		for _, status := range []tunCleanupStatus{tunCleanupRoutesPresent, tunCleanupAdapterQuery, tunCleanupRoutesQuery} {
			var elapsed time.Duration
			removals := 0
			got := waitTunNetworkCleanupWithFallback(
				func() tunCleanupStatus { return status },
				func() { removals++ },
				func() time.Time { return time.Unix(0, int64(elapsed)) },
				func(d time.Duration) { elapsed += d },
			)
			if got != status || removals != 0 {
				t.Fatalf("status=%v got=%v removals=%d", status, got, removals)
			}
		}
	})
}

func TestTunCleanupExitDetails(t *testing.T) {
	for _, tt := range []struct {
		status tunCleanupStatus
		pieces []string
	}{
		{tunCleanupCore, []string{"内核进程已退出"}},
		{tunCleanupAdapterPresent, []string{"仍检测到本次 TUN 虚拟网卡"}},
		{tunCleanupRoutesPresent, []string{"仍检测到本次 TUN 路由"}},
		{tunCleanupAdapterQuery | tunCleanupRoutesQuery, []string{"网卡查询失败", "路由查询失败"}},
		{tunCleanupCore | tunCleanupStage, []string{"内核进程已退出", "临时工作目录"}},
	} {
		code := uint32(tt.status.exitCode())
		if got := tunCleanupFromExit(code); got != tt.status {
			t.Fatalf("decode %d: got %d, want %d", code, got, tt.status)
		}
		err := tunExitError(code)
		if !errors.Is(err, errTunCleanup) {
			t.Fatalf("%d must block retry: %v", code, err)
		}
		for _, piece := range tt.pieces {
			if !strings.Contains(err.Error(), piece) {
				t.Fatalf("%d: %q does not contain %q", code, err, piece)
			}
		}
	}
	for _, code := range []uint32{tunCleanupExitBase, 0xc0000005, 0x200 | tunCleanupExitBase | uint32(tunCleanupCore)} {
		if tunCleanupFromExit(code) != 0 || !errors.Is(tunExitError(code), errTunCleanup) {
			t.Fatalf("unknown helper exit code %x must fail closed", code)
		}
	}
	if tunExitError(0) != nil || errors.Is(tunExitError(tunExitForced), errTunCleanup) {
		t.Fatal("confirmed clean exits must not latch the cleanup guard")
	}
}

func TestTunCleanupPollPacing(t *testing.T) {
	for _, tc := range []struct {
		elapsed time.Duration
		want    time.Duration
	}{
		{0, 50 * time.Millisecond},
		{1499 * time.Millisecond, 50 * time.Millisecond},
		{1500 * time.Millisecond, tunCleanupPoll},
		{4 * time.Second, tunCleanupPoll},
	} {
		if got := tunCleanupPollInterval(tc.elapsed); got != tc.want {
			t.Fatalf("tunCleanupPollInterval(%v) = %v, want %v", tc.elapsed, got, tc.want)
		}
	}
	var elapsed time.Duration
	var steps []time.Duration
	got := waitTunNetworkCleanup(func() tunCleanupStatus {
		if elapsed < 250*time.Millisecond {
			return tunCleanupAdapterPresent
		}
		return 0
	}, func() time.Time { return time.Unix(0, int64(elapsed)) }, func(d time.Duration) {
		steps = append(steps, d)
		elapsed += d
	})
	if got != 0 || elapsed != 250*time.Millisecond || len(steps) != 5 {
		t.Fatalf("fast cleanup pacing: status=%v elapsed=%v steps=%v", got, elapsed, steps)
	}
}
