package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTunRulePreflightBeforeNetwork(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte("payload: [example.org]"))
	}))
	defer server.Close()
	source := "mode: rule\nproxies: []\nproxy-groups:\n  - {name: auto, type: unsupported-group, proxies: [DIRECT]}\nrule-providers:\n  external: {type: http, behavior: domain, url: '" + server.URL + "'}\nrules: ['RULE-SET,external,DIRECT', 'MATCH,DIRECT']\n"
	if err := preflightTunResourceConfig([]byte(source)); err == nil || !strings.Contains(err.Error(), "策略组") {
		t.Fatalf("missing compatibility error: %v", err)
	}
	if calls != 0 {
		t.Fatal("download preceded node/group validation")
	}
	inline := []byte(tunTestInlineProfile)
	got, err := prepareTunRuleProviders(context.Background(), inline)
	if err != nil || string(got) != string(inline) {
		t.Fatal("plain inline input changed")
	}
}
