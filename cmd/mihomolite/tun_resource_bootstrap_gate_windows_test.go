package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/windows"
)

func TestTunPrepareResourcesDirectComplete32(t *testing.T) {
	var source strings.Builder
	source.WriteString("rule-providers:\n")
	for i := 0; i < 32; i++ {
		fmt.Fprintf(&source, " r%d: {type: http, behavior: domain, format: text, url: 'https://resource.invalid/r%d'}\n", i, i)
	}
	source.WriteString("rules:\n")
	for i := 0; i < 32; i++ {
		fmt.Fprintf(&source, " - RULE-SET,r%d,DIRECT\n", i)
	}
	a := &Application{dataDir: t.TempDir()}
	var calls atomic.Int32
	bundle, err := a.prepareTunResourcesWithBootstrap(context.Background(), []byte(source.String()), func(context.Context, string) ([]byte, error) {
		calls.Add(1)
		return []byte("example.invalid\n"), nil
	}, func(context.Context, string, []byte) (tunRuleDownloadSession, error) {
		t.Error("complete first pass started a bootstrap")
		return nil, errors.New("unexpected bootstrap")
	})
	_, resources, unpackErr := unpackTunResourceBundle(bundle)
	if err != nil || unpackErr != nil || calls.Load() != 32 || len(resources) != 32 {
		t.Fatalf("first pass incomplete: calls=%d resources=%d err=%v", calls.Load(), len(resources), err)
	}
}

func TestTunResourceConfirmedRejectionPreventsRetry(t *testing.T) {
	started := make(chan struct{}, 2)
	gate := make(chan struct{})
	go func() { <-started; <-started; close(gate) }()
	source := []byte(`rule-providers:
 first: {type: http, behavior: domain, format: text, url: 'https://resource.invalid/1'}
 second: {type: http, behavior: domain, format: text, url: 'https://resource.invalid/2'}
rules: ['RULE-SET,first,DIRECT', 'RULE-SET,second,DIRECT']
`)
	a := &Application{dataDir: t.TempDir()}
	_, err := a.prepareTunResourcesWithBootstrap(context.Background(), source, func(_ context.Context, address string) ([]byte, error) {
		started <- struct{}{}
		<-gate
		if strings.HasSuffix(address, "/2") {
			return nil, errTunRuleContent
		}
		return nil, errors.New("synthetic-acquisition-failure")
	}, func(context.Context, string, []byte) (tunRuleDownloadSession, error) {
		t.Error("confirmed rejection hidden by acquisition failure")
		return nil, errors.New("unexpected bootstrap")
	})
	var classified *tunResourcePreparationError
	if !errors.As(err, &classified) || classified.index != 2 || classified.download {
		t.Fatalf("confirmed rejection not retained: %v", err)
	}
}

func TestTunRuleBootstrapPendingBlocksLaterOperations(t *testing.T) {
	for _, phase := range []string{"startup", "close"} {
		t.Run(phase, func(t *testing.T) {
			a, proxy, _ := connectionPolicyTestApp(t)
			a.connectionMode = connectionModeTun
			if err := os.MkdirAll(a.dataDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(a.dataDir, "source.yaml"), []byte("rules: ['MATCH,DIRECT']\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(a.baseDir, "runtime"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(a.baseDir, "runtime", coreExecutable), []byte("synthetic"), 0600); err != nil {
				t.Fatal(err)
			}
			if !a.State().CanConnect {
				t.Fatal("fixture cannot connect before pending cleanup")
			}
			done := make(chan struct{})
			defer func() {
				select {
				case <-done:
				default:
					close(done)
				}
			}()
			pending := &tunRuleBootstrapExitPending{done: done}
			starts := 0
			_, err := a.prepareTunResourcesWithBootstrap(context.Background(), []byte(tunBootstrapTestSource), func(context.Context, string) ([]byte, error) {
				return nil, errors.New("synthetic-acquisition-failure")
			}, func(context.Context, string, []byte) (tunRuleDownloadSession, error) {
				starts++
				if phase == "startup" {
					return nil, pending
				}
				return &tunBootstrapFakeSession{closeErr: pending}, nil
			})
			if !errors.Is(err, errTunRuleBootstrapPending) || starts != 1 || a.State().CanConnect {
				t.Fatalf("pending cleanup not retained: %v", err)
			}
			if err := a.requestConnect(); !errors.Is(err, errTunRuleBootstrapPending) {
				t.Fatalf("manual connect bypassed pending cleanup: %v", err)
			}
			if err := a.startCoreForIntent(0); !errors.Is(err, errTunRuleBootstrapPending) {
				t.Fatalf("queued connection bypassed pending cleanup: %v", err)
			}
			tunLifecycleSwitch(t, a, `{"mode":"system"}`, http.StatusConflict)
			_, err = a.prepareTunResourcesWithBootstrap(context.Background(), []byte(tunBootstrapTestSource), func(context.Context, string) ([]byte, error) {
				t.Error("pending process allowed another resource fetch")
				return nil, nil
			}, func(context.Context, string, []byte) (tunRuleDownloadSession, error) {
				t.Error("pending process allowed another bootstrap")
				return nil, nil
			})
			if !errors.Is(err, errTunRuleBootstrapPending) {
				t.Fatal("preparation did not honor pending cleanup")
			}
			a.mu.Lock()
			diagnostic := a.tunDiagnosticsLocked(nil, "")
			a.mu.Unlock()
			if diagnostic.Core.Status != "error" || len(diagnostic.Actions) != 0 {
				t.Fatal("pending cleanup offered unsafe retry")
			}
			close(done)
			if state := a.State(); !state.CanConnect || state.Running || state.ConnectionRetry.Active {
				t.Fatal("confirmed exit did not allow manual-only retry")
			}
			tunLifecycleSwitch(t, a, `{"mode":"system"}`, http.StatusOK)
			tunLifecycleRequireNoProxyWrites(t, proxy)
		})
	}
}

func TestTunRuleBootstrapWaitConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     uint32
		waitErr    error
		cleanupErr error
		confirmed  bool
	}{
		{name: "signaled", status: windows.WAIT_OBJECT_0, confirmed: true},
		{name: "cleanup-failed-after-exit", status: windows.WAIT_OBJECT_0, cleanupErr: errors.New("synthetic-private-cleanup-error"), confirmed: true},
		{name: "wait-failed", status: windows.WAIT_FAILED, waitErr: errors.New("synthetic-private-wait-error")},
		{name: "timeout", status: uint32(windows.WAIT_TIMEOUT)},
		{name: "abandoned", status: windows.WAIT_ABANDONED},
		{name: "unexpected-status", status: 2},
		{name: "signaled-with-error", status: windows.WAIT_OBJECT_0, waitErr: errors.New("synthetic-private-wait-error")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			process := &tunRuleBootstrapProcess{done: make(chan struct{})} // No native handles or process.
			cleanupCalls := 0
			process.completeWait(tc.status, tc.waitErr, func() error {
				cleanupCalls++
				return tc.cleanupErr
			})
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			err := process.Close(ctx)
			if tc.confirmed {
				select {
				case <-process.done:
				default:
					t.Fatal("confirmed exit did not publish completion")
				}
				if cleanupCalls != 1 || errors.Is(err, errTunRuleBootstrapPending) || (err != nil) != (tc.cleanupErr != nil) {
					t.Fatalf("confirmed exit cleanup result lost: calls=%d err=%v", cleanupCalls, err)
				}
				if err != nil && strings.Contains(err.Error(), "synthetic-private") {
					t.Fatal("raw cleanup error leaked")
				}
				return
			}
			defer close(process.done) // Release only this synthetic test's retained waiter.
			select {
			case <-process.done:
				t.Fatal("anomalous wait published an exit confirmation")
			default:
			}
			var pending *tunRuleBootstrapExitPending
			if cleanupCalls != 0 || !errors.As(err, &pending) || pending.done != process.done {
				t.Fatalf("unconfirmed wait failed to retain process gate: calls=%d err=%v", cleanupCalls, err)
			}
			a := &Application{}
			a.retainTunRuleBootstrapCleanup(err)
			a.mu.Lock()
			blocked := a.tunRuleBootstrapCleanupPendingLocked()
			a.mu.Unlock()
			if !blocked {
				t.Fatal("unconfirmed wait allowed a later connection")
			}
		})
	}
}
