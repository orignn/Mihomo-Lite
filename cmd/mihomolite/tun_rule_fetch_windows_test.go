package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFetchTunRuleResourceOwnedProxyAndState(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		_, _ = w.Write([]byte("payload: [proxy.example]"))
	}))
	defer proxy.Close()
	address, _ := url.Parse(proxy.URL)
	data, err := fetchTunRuleResourceRoute(context.Background(), "http://resource.invalid/list.mrs", address)
	if err != nil || string(data) != "payload: [proxy.example]" || proxied.Load() != 1 {
		t.Fatalf("owned proxy route failed: %v", err)
	}
	for _, app := range []*Application{
		{shuttingDown: true},
		{tunCleanupUnconfirmed: true},
		{core: &coreSession{stopping: true}},
		{core: &coreSession{tun: &tunProcess{}}},
	} {
		if _, err := app.fetchTunRuleResource(context.Background(), proxy.URL); err != errConnectionCancelled {
			t.Fatalf("blocked state must perform no network request: %v", err)
		}
	}
	if proxied.Load() != 1 {
		t.Fatal("blocked state made a network request")
	}
}

func TestFetchTunRuleResourceOwnedProxyFailureNeverDirect(t *testing.T) {
	var direct, proxied atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		_, _ = w.Write([]byte("example.invalid\n"))
	}))
	defer destination.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	address, _ := url.Parse(proxy.URL)
	if _, err := fetchTunRuleResourceRoute(context.Background(), destination.URL, address); err == nil {
		t.Fatal("failed owned route unexpectedly succeeded")
	}
	if proxied.Load() != 1 || direct.Load() != 0 {
		t.Fatal("failed owned route fell back to direct")
	}
}

func TestFetchTunRuleResourceCancelInFlight(t *testing.T) {
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := fetchTunRuleResource(ctx, server.URL); done <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("cancellation not propagated: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request survived cancellation")
	}
}

func TestFetchTunRuleResourceBounded(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write([]byte("payload: [example.com]"))
		case "/large":
			_, _ = w.Write([]byte(strings.Repeat("x", (32<<20)+1)))
		case "/redirect":
			w.Header().Set("Location", "/ok")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer server.Close()
	// A bogus ambient proxy must not affect ordinary direct provider fetches.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	for _, tc := range []struct {
		path string
		pass bool
	}{{"/ok", true}, {"/redirect", true}, {"/large", false}, {"/missing", false}} {
		t.Run(tc.path, func(t *testing.T) {
			data, err := fetchTunRuleResource(context.Background(), server.URL+tc.path)
			if (err == nil) != tc.pass {
				t.Fatalf("success=%t err=%v", tc.pass, err)
			}
			if tc.pass && string(data) != "payload: [example.com]" {
				t.Fatal("changed resource")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fetchTunRuleResource(ctx, server.URL+"/ok"); err == nil {
		t.Fatal("cancelled request succeeded")
	}
	for _, address := range []string{"file:///secret", "http://user:secret@example.com/", "invalid"} {
		if _, err := fetchTunRuleResource(context.Background(), address); err == nil {
			t.Fatal("unsafe address accepted")
		} else if strings.Contains(err.Error(), "secret") {
			t.Fatal("address leaked")
		}
	}
}
