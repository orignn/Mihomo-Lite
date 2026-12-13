package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestTunDefaultFakeIPFilterAndTTLDefaults(t *testing.T) {
	defaults := defaultTunFakeIPFilter()
	if len(defaults) == 0 {
		t.Fatal("expected non-empty default fake-ip-filter")
	}
	for _, entry := range defaults {
		if !tunDNSDomainReference(entry, nil, false) {
			t.Fatalf("default fake-ip-filter entry %q failed validation", entry)
		}
	}

	t.Run("blacklist without explicit filter gets defaults and short TTL", func(t *testing.T) {
		n := tunDNSFixtureNode(t, `
nameserver: [223.5.5.5]
`)
		out, err := projectTunDNS(n, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out["fake-ip-ttl"] != tunDefaultFakeIPTTL {
			t.Fatalf("expected default fake-ip-ttl %d, got %v", tunDefaultFakeIPTTL, out["fake-ip-ttl"])
		}
		if !reflect.DeepEqual(out["fake-ip-filter"], defaultTunFakeIPFilter()) {
			t.Fatalf("expected default fake-ip-filter, got %v", out["fake-ip-filter"])
		}
	})

	t.Run("explicit fake-ip-ttl and empty fake-ip-filter are preserved", func(t *testing.T) {
		n := tunDNSFixtureNode(t, `
fake-ip-ttl: 0
fake-ip-filter: []
`)
		out, err := projectTunDNS(n, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out["fake-ip-ttl"] != 0 {
			t.Fatalf("expected explicit fake-ip-ttl 0, got %v", out["fake-ip-ttl"])
		}
		if !reflect.DeepEqual(out["fake-ip-filter"], []string{}) {
			t.Fatalf("expected explicit empty fake-ip-filter, got %v", out["fake-ip-filter"])
		}
	})

	t.Run("whitelist mode without filter does not inject blacklist defaults", func(t *testing.T) {
		n := tunDNSFixtureNode(t, `
fake-ip-filter-mode: whitelist
`)
		out, err := projectTunDNS(n, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, exists := out["fake-ip-filter"]; exists {
			t.Fatalf("whitelist mode must not receive blacklist defaults: %v", out["fake-ip-filter"])
		}
	})
}

func TestTunReadyPollPacing(t *testing.T) {
	if got := tunReadyWaitMillis(false); got != 50 {
		t.Fatalf("startup wait millis = %d, want 50", got)
	}
	if got := tunReadyWaitMillis(true); got != 100 {
		t.Fatalf("steady wait millis = %d, want 100", got)
	}
	cases := []struct {
		ready   bool
		elapsed time.Duration
		want    time.Duration
	}{
		{false, 0, 50 * time.Millisecond},
		{false, 1999 * time.Millisecond, 50 * time.Millisecond},
		{false, 2 * time.Second, 150 * time.Millisecond},
		{false, 5999 * time.Millisecond, 150 * time.Millisecond},
		{false, 6 * time.Second, 350 * time.Millisecond},
		{true, 0, 350 * time.Millisecond},
		{true, 100 * time.Millisecond, 350 * time.Millisecond},
	}
	for _, tc := range cases {
		if got := tunReadyCheckInterval(tc.ready, tc.elapsed); got != tc.want {
			t.Fatalf("tunReadyCheckInterval(%v, %v) = %v, want %v", tc.ready, tc.elapsed, got, tc.want)
		}
	}
}

func TestTunDNSFlushAfterCleanupConfirmation(t *testing.T) {
	t.Run("normal disconnect flushes DNS cache once", func(t *testing.T) {
		a, _, _ := connectionPolicyTestApp(t)
		a.connectionMode = connectionModeTun
		var flushes atomic.Int32
		a.tunDNSFlush = func() error {
			flushes.Add(1)
			return nil
		}
		done := make(chan struct{})
		session := &coreSession{
			tun:      &tunProcess{done: done, result: func() error { return nil }, identity: tunSessionIdentity{adapter: tunTestAdapter, luid: 77}},
			done:     make(chan struct{}),
			ready:    true,
			stopping: true,
		}
		a.core = session
		go a.watchTunCore(session)
		close(done)
		<-session.done
		if got := flushes.Load(); got != 1 {
			t.Fatalf("expected 1 DNS flush after clean stop, got %d", got)
		}
	})

	t.Run("unconfirmed cleanup skips flush until recheck or deferred cleanup succeeds", func(t *testing.T) {
		a, _, _ := connectionPolicyTestApp(t)
		a.connectionMode = connectionModeTun
		var flushes atomic.Int32
		a.tunDNSFlush = func() error {
			flushes.Add(1)
			return nil
		}
		id := tunSessionIdentity{adapter: tunTestAdapter, luid: 88}
		done := make(chan struct{})
		session := &coreSession{
			tun:      &tunProcess{done: done, result: func() error { return tunCleanupOutcome{status: tunCleanupAdapterPresent} }, identity: id},
			done:     make(chan struct{}),
			ready:    true,
			stopping: false,
		}
		a.core = session
		go a.watchTunCore(session)
		close(done)
		<-session.done
		if got := flushes.Load(); got != 0 {
			t.Fatalf("expected 0 DNS flushes while cleanup is unconfirmed, got %d", got)
		}

		// Manual recheck with residual still present does not flush.
		a.tunCleanupProbe = func(tunSessionIdentity) tunNetworkObservation {
			return tunNetworkObservation{status: tunCleanupAdapterPresent}
		}
		req := httptest.NewRequest(http.MethodPost, "/api/tun/recheck-cleanup", nil)
		rec := httptest.NewRecorder()
		a.handleTunCleanupRecheck(rec, req)
		if rec.Code != http.StatusOK || flushes.Load() != 0 {
			t.Fatalf("residual recheck should not flush DNS: status=%d flushes=%d", rec.Code, flushes.Load())
		}

		// Manual recheck confirming clean network flushes once.
		a.tunCleanupProbe = func(tunSessionIdentity) tunNetworkObservation {
			return tunNetworkObservation{status: 0}
		}
		req = httptest.NewRequest(http.MethodPost, "/api/tun/recheck-cleanup", nil)
		rec = httptest.NewRecorder()
		a.handleTunCleanupRecheck(rec, req)
		if rec.Code != http.StatusOK || flushes.Load() != 1 {
			t.Fatalf("clean recheck should flush DNS once: status=%d flushes=%d", rec.Code, flushes.Load())
		}
	})

	t.Run("deferred cleanup flushes DNS cache once after two clean probes", func(t *testing.T) {
		a, _, _ := connectionPolicyTestApp(t)
		a.connectionMode = connectionModeTun
		id := tunSessionIdentity{adapter: tunTestAdapter, luid: 99}
		a.tunCleanupUnconfirmed = true
		a.tunCleanupTarget = id
		a.tunCleanupDeferred = id
		var flushes atomic.Int32
		a.tunDNSFlush = func() error {
			flushes.Add(1)
			return nil
		}
		a.tunCleanupProbe = func(tunSessionIdentity) tunNetworkObservation {
			return tunNetworkObservation{status: 0}
		}
		if !a.observeDeferredTunCleanup(context.Background(), id) {
			t.Fatal("first clean observation should keep watching")
		}
		if flushes.Load() != 0 {
			t.Fatalf("first clean observation must not flush DNS early, got %d", flushes.Load())
		}
		if a.observeDeferredTunCleanup(context.Background(), id) {
			t.Fatal("second clean observation should finish deferred cleanup")
		}
		if flushes.Load() != 1 {
			t.Fatalf("expected 1 DNS flush after deferred cleanup confirmation, got %d", flushes.Load())
		}
	})
}
