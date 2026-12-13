package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTunRuleProviderHTTPProjection(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte("payload:\n  - '+.example.net'\n  - example.org\n"))
	}))
	defer server.Close()
	source := []byte("mode: rule\nproxies: []\nrule-providers:\n  external:\n    type: http\n    behavior: domain\n    format: yaml\n    url: " + server.URL + "/rules\n    path: ./untrusted.yaml\n    interval: 86400\nrules:\n  - RULE-SET,external,REJECT\n  - MATCH,DIRECT\n")
	expanded, err := expandTunRuleProviders(context.Background(), source, fetchTunRuleResource)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := renderTunProfile(expanded, tunTestAdapter)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("resource not fetched exactly once")
	}
	for _, bad := range []string{"rule-providers:", "RULE-SET", server.URL, "untrusted.yaml"} {
		if strings.Contains(string(rendered), bad) {
			t.Fatal("provider metadata reached privileged profile")
		}
	}
	for _, want := range []string{"DOMAIN-SUFFIX,example.net,REJECT", "DOMAIN,example.org,REJECT", "MATCH,DIRECT"} {
		if !strings.Contains(string(rendered), want) {
			t.Fatalf("missing projected rule %s", want)
		}
	}
}
