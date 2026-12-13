//go:build windows

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestOPT035SSEShutsDownGracefully(t *testing.T) {
	for _, clients := range []int{1, 3} {
		t.Run(fmt.Sprintf("clients-%d", clients), func(t *testing.T) {
			a := httpTestApplication(t)
			proxy := &lifecycleProxy{owned: true}
			a.proxy = proxy
			coreDone := make(chan struct{})
			close(coreDone)
			// An owned proxy snapshot, but no real process, proxy, or registry.
			a.core = &coreSession{cmd: &exec.Cmd{}, done: coreDone, proxyStarted: true}
			a.proxyOn = true
			lifecycle, stop := context.WithCancel(context.Background())
			defer stop()
			a.lifecycleContext = lifecycle

			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := &http.Server{Handler: a.Routes()}
			served := make(chan error, 1)
			go func() { served <- server.Serve(ln) }()
			t.Cleanup(func() {
				_ = server.Close()
				if err := <-served; !errors.Is(err, http.ErrServerClosed) {
					t.Error(err)
				}
			})
			transport := &http.Transport{} // no environment or system proxy
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			streams := make([]*bufio.Reader, 0, clients)
			for i := 0; i < clients; i++ {
				resp, err := client.Get("http://" + ln.Addr().String() + "/api/events")
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
					t.Fatalf("client %d: status %d; content type %q", i, resp.StatusCode, resp.Header.Get("Content-Type"))
				}
				body := bufio.NewReader(resp.Body)
				for _, prefix := range []string{"event: state\n", "data: {", "\n"} {
					line, err := body.ReadString('\n')
					if err != nil || !strings.HasPrefix(line, prefix) {
						t.Fatalf("client %d: initial SSE frame missing %q; read error %v", i, prefix, err)
					}
				}
				streams = append(streams, body)
			}

			// Exercise the launcher shutdown paths with a shortened HTTP budget.
			// Keeping every client open here exposes a forced Close as a failure.
			started := time.Now()
			stop()
			shutdownErr := a.shutdownHTTP(server, 500*time.Millisecond)
			if shutdownErr != nil {
				t.Errorf("graceful shutdown failed after %s: %v (forced Close)", time.Since(started).Round(time.Millisecond), shutdownErr)
			}
			// The fixture has no subscription worker, and HTTP shutdown just returned.
			done := make(chan struct{})
			close(done)
			if err := a.finishShutdown(done, done); err != nil {
				t.Errorf("launcher cleanup failed: %v", err)
			}
			if enables, disables, owned := proxy.counts(); enables != 0 || disables != 1 || owned {
				t.Errorf("fake proxy cleanup: enables=%d disables=%d owned=%v; want 0, 1, false", enables, disables, owned)
			}
			a.mu.Lock()
			coreCleared := a.core == nil && !a.proxyOn
			a.mu.Unlock()
			if !coreCleared {
				t.Error("synthetic core/ownership not cleared")
			}
			for i, body := range streams {
				if _, err := io.Copy(io.Discard, body); err != nil {
					t.Errorf("client %d did not reach clean EOF: %v", i, err)
				}
			}
			a.events.mu.Lock()
			remaining := len(a.events.clients)
			a.events.mu.Unlock()
			if remaining != 0 {
				t.Errorf("%d SSE subscriptions remain after shutdown", remaining)
			}
			if shutdownErr == nil {
				t.Logf("%d stream(s) drained without force close in %s; fake proxy cleanup ran once", clients, time.Since(started).Round(time.Millisecond))
			}
		})
	}
}

func TestOPT035SSERejectsNewStreamAfterExitBegins(t *testing.T) {
	a := httpTestApplication(t)
	lifecycle, stop := context.WithCancel(context.Background())
	a.lifecycleContext = lifecycle
	stop()
	server := httptest.NewServer(a.Routes())
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	for _, tc := range []struct {
		path string
		want int
	}{{"/api/events", http.StatusServiceUnavailable}, {"/api/state", http.StatusOK}} {
		resp, err := client.Get(server.URL + tc.path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s returned %d after lifecycle cancel; want %d", tc.path, resp.StatusCode, tc.want)
		}
	}
}
