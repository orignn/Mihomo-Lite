package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func tunProviderTestConfig(definitions, rules string) []byte {
	return []byte("rule-providers:\n" + definitions + "rules:\n" + rules + "  - MATCH,DIRECT\n")
}

func TestExpandTunRuleProvidersOrderAndTargets(t *testing.T) {
	input := tunProviderTestConfig("  domains:\n    type: http\n    behavior: domain\n    url: https://example.test/private?secret=token\n    path: C:/never/read\n    interval: 600\n  ips:\n    type: inline\n    behavior: ipcidr\n    format: text\n    payload: [192.0.2.7/24]\n  unused:\n    type: http\n    behavior: domain\n    url: https://unused.test/\n", "  - DOMAIN,first.test,DIRECT\n  - RULE-SET,domains,REJECT\n  - RULE-SET,ips,DIRECT,no-resolve\n  - RULE-SET,domains,DIRECT\n")
	calls := 0
	out, err := expandTunRuleProviders(context.Background(), input, func(ctx context.Context, url string) ([]byte, error) {
		calls++
		if url != "https://example.test/private?secret=token" {
			t.Fatal("unexpected URL")
		}
		return []byte("payload: [plain.test, '+.suffix.test', 'other.test']\n"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("fetch calls %d", calls)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	if mappingValue(root, "rule-providers") != nil || strings.Contains(string(out), "secret=token") || strings.Contains(string(out), "never/read") {
		t.Fatal("provider metadata survived")
	}
	var got []string
	for _, n := range mappingValue(root, "rules").Content {
		got = append(got, n.Value)
	}
	want := []string{"DOMAIN,first.test,DIRECT", "DOMAIN,plain.test,REJECT", "DOMAIN-SUFFIX,suffix.test,REJECT", "DOMAIN,other.test,REJECT", "IP-CIDR,192.0.2.0/24,DIRECT,no-resolve", "DOMAIN,plain.test,DIRECT", "DOMAIN-SUFFIX,suffix.test,DIRECT", "DOMAIN,other.test,DIRECT", "MATCH,DIRECT"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rules mismatch: %v", got)
	}
	if _, err := renderTunProfile(out, "MihomoLite-123456abcdef"); err != nil {
		t.Fatal(err)
	}
}

func TestExpandTunRuleProvidersClassicalAndText(t *testing.T) {
	input := tunProviderTestConfig("  rules:\n    type: http\n    behavior: classical\n    format: text\n    url: https://example.test/rules\n", "  - RULE-SET,rules,DIRECT,no-resolve\n")
	out, err := expandTunRuleProviders(context.Background(), input, func(context.Context, string) ([]byte, error) {
		return []byte("# comment\r\nDOMAIN,example.test\r\nDOMAIN-SUFFIX,suffix.test\nDOMAIN-KEYWORD,keyword\nIP-CIDR,198.51.100.1/24\n"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "IP-CIDR,198.51.100.0/24,DIRECT,no-resolve") {
		t.Fatal("missing CIDR option")
	}
	if strings.Contains(string(out), "DOMAIN,example.test,DIRECT,no-resolve") {
		t.Fatal("domain no-resolve changed syntax")
	}
}

func TestExpandTunRuleProvidersRejectsUnsafeInput(t *testing.T) {
	base := "  p:\n    type: inline\n    behavior: domain\n    payload: [example.test]\n"
	tests := map[string][]byte{
		"duplicate":        []byte("rules: [MATCH,DIRECT]\nrules: [MATCH,REJECT]\n"),
		"multi document":   []byte("rules: ['MATCH,DIRECT']\n---\nrules: ['MATCH,DIRECT']\n"),
		"alias":            []byte("rule-providers: {p: &p {type: inline, behavior: domain, payload: [example.test]}, q: *p}\nrules: ['RULE-SET,p,DIRECT','MATCH,DIRECT']\n"),
		"missing":          tunProviderTestConfig(base, "  - RULE-SET,missing,DIRECT\n"),
		"unknown policy":   tunProviderTestConfig(base, "  - RULE-SET,p,missing\n"),
		"bad option":       tunProviderTestConfig(base, "  - RULE-SET,p,DIRECT,resolve\n"),
		"provider header":  tunProviderTestConfig(base+"    header: {Authorization: token}\n", "  - RULE-SET,p,DIRECT\n"),
		"provider proxy":   tunProviderTestConfig(base+"    proxy: DIRECT\n", "  - RULE-SET,p,DIRECT\n"),
		"file":             tunProviderTestConfig(strings.Replace(base, "type: inline", "type: file", 1), "  - RULE-SET,p,DIRECT\n"),
		"mrs":              tunProviderTestConfig(base+"    format: mrs\n", "  - RULE-SET,p,DIRECT\n"),
		"duplicate nested": tunProviderTestConfig(base+"    behavior: ipcidr\n", "  - RULE-SET,p,DIRECT\n"),
	}
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			if out, err := expandTunRuleProviders(context.Background(), input, nil); err == nil || out != nil {
				t.Fatal("accepted unsafe configuration")
			}
		})
	}
	for _, entry := range []string{".example.test", "*.example.test", "foo.*.test", "+.*.test", "192.0.2.0/24,DIRECT"} {
		input := tunProviderTestConfig(strings.Replace(base, "example.test", entry, 1), "  - RULE-SET,p,DIRECT\n")
		if _, err := expandTunRuleProviders(context.Background(), input, nil); err == nil {
			t.Fatal("accepted invalid domain")
		}
	}
	for _, entry := range []string{"MATCH", "GEOIP,CN", "RULE-SET,other", "DOMAIN,example.test,REJECT", "IP-CIDR,::/0", "IP-CIDR,192.0.2.0/24,no-resolve", "DOMAIN,*.test"} {
		def := "  p:\n    type: inline\n    behavior: classical\n    payload:\n      - '" + entry + "'\n"
		if _, err := expandTunRuleProviders(context.Background(), tunProviderTestConfig(def, "  - RULE-SET,p,DIRECT\n"), nil); err == nil {
			t.Fatalf("accepted unsafe classical entry %s", entry)
		}
	}
}

func TestExpandTunRuleProvidersResourceValidationAndRedaction(t *testing.T) {
	input := tunProviderTestConfig("  p:\n    type: http\n    behavior: domain\n    url: https://example.test/private?secret=token\n", "  - RULE-SET,p,DIRECT\n")
	for _, body := range []string{"payload: [example.test]\n---\npayload: [other.test]", "payload: [example.test]\npayload: [other.test]", "payload: &p [example.test]\nother: *p", "payload: [example.test]\nproxy: token", "payload: [123]", "bad-secret-content: ["} {
		_, err := expandTunRuleProviders(context.Background(), input, func(context.Context, string) ([]byte, error) { return []byte(body), nil })
		if err == nil {
			t.Fatal("accepted invalid response")
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "example.test") {
			t.Fatal("error leaked content")
		}
	}
	_, err := expandTunRuleProviders(context.Background(), input, func(context.Context, string) ([]byte, error) {
		return nil, errors.New("https://example.test/private?secret=token")
	})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("fetch error leaked")
	}
}

func TestExpandTunRuleProvidersLimitsAndCancellation(t *testing.T) {
	httpDef := "  p:\n    type: http\n    behavior: domain\n    format: text\n    url: https://example.test/rules\n"
	input := tunProviderTestConfig(httpDef, "  - RULE-SET,p,DIRECT\n")
	_, err := expandTunRuleProviders(context.Background(), input, func(context.Context, string) ([]byte, error) { return make([]byte, tunMaxRuleProviderBytes+1), nil })
	if err == nil {
		t.Fatal("accepted oversized resource")
	}
	defs, rules := "", ""
	for i := 0; i < 33; i++ {
		defs += strings.Replace(httpDef, "p:", fmt.Sprintf("p%d:", i), 1)
	}
	if _, err := expandTunRuleProviders(context.Background(), tunProviderTestConfig(defs, ""), nil); err == nil {
		t.Fatal("accepted 33 providers")
	}
	defs, rules = "", ""
	for i := 0; i < 5; i++ {
		defs += strings.Replace(httpDef, "p:", fmt.Sprintf("p%d:", i), 1)
		rules += fmt.Sprintf("  - RULE-SET,p%d,DIRECT\n", i)
	}
	body := []byte("example.test\n#" + strings.Repeat("x", (1<<20)-14))
	_, err = expandTunRuleProviders(context.Background(), tunProviderTestConfig(defs, rules), func(context.Context, string) ([]byte, error) { return body, nil })
	if err == nil {
		t.Fatal("accepted oversized total")
	}
	big := []byte(strings.Repeat("example.test\n", tunMaxRules))
	_, err = expandTunRuleProviders(context.Background(), input, func(context.Context, string) ([]byte, error) { return big, nil })
	if err == nil {
		t.Fatal("accepted excessive expanded rules")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := expandTunRuleProviders(ctx, input, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel ignored")
	}
	ctx, cancel = context.WithCancel(context.Background())
	_, err = expandTunRuleProviders(ctx, input, func(c context.Context, _ string) ([]byte, error) {
		if c != ctx {
			t.Fatal("context not forwarded")
		}
		cancel()
		return []byte("example.test"), nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("fetch cancellation ignored")
	}
}
