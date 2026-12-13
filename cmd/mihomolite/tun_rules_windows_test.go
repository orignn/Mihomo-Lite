package main

import (
	"gopkg.in/yaml.v3"
	"strings"
	"testing"
)

func TestTunRulesGeneratedUnifiedPolicy(t *testing.T) {
	const source = `proxies:
  - {name: synthetic, type: ss, server: 192.0.2.2, port: 443, cipher: aes-128-gcm, password: synthetic}
proxy-groups:
  - {name: choice, type: select, proxies: [synthetic]}
rules: [MATCH,DIRECT]
`
	// YAML flow strings containing commas must be quoted.
	base := strings.ReplaceAll(source, "[MATCH,DIRECT]", "['MATCH,DIRECT']")
	custom := []CustomRule{{Type: "DOMAIN", Value: "example.test", Policy: unifiedProxyName, Enabled: true}}
	for _, tc := range []struct {
		name, src string
		fail      bool
	}{
		{"inline", base, false},
		{"no nodes rejects", "proxies: []\nrules: ['MATCH,DIRECT']\n", false},
		{"explicit unsupported option", strings.ReplaceAll(base, "type: select, proxies:", "type: select, empty-fallback: DIRECT, proxies:"), true},
		{"reserved name collision", strings.ReplaceAll(base, "name: choice", "name: 统一代理"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := prepareTunRuleConfig([]byte(tc.src), custom)
			if err == nil {
				merged, err = renderTunProfile(merged, tunTestAdapter)
			}
			if tc.fail {
				if err == nil {
					t.Fatal("unsafe configuration accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var cfg struct {
				Groups []struct {
					Name    string   `yaml:"name"`
					Proxies []string `yaml:"proxies"`
				} `yaml:"proxy-groups"`
				Rules []string `yaml:"rules"`
			}
			if yaml.Unmarshal(merged, &cfg) != nil {
				t.Fatal("decode projected configuration")
			}
			if len(cfg.Rules) != 2 || cfg.Rules[0] != "DOMAIN,example.test,统一代理" {
				t.Fatal("custom rule lost or rerouted")
			}
			found := false
			for _, g := range cfg.Groups {
				if g.Name == unifiedProxyName {
					found = true
					if len(g.Proxies) == 0 || g.Proxies[0] == "DIRECT" {
						t.Fatal("unified policy fell back to direct")
					}
					if tc.name == "no nodes rejects" && g.Proxies[0] != "REJECT" {
						t.Fatal("empty policy must reject")
					}
				}
			}
			if !found {
				t.Fatal("generated policy missing")
			}
		})
	}
}

func TestTunRulesMissingPolicyDiagnostic(t *testing.T) {
	_, err := prepareTunRuleConfig([]byte("rules: ['MATCH,DIRECT']\n"), []CustomRule{{Type: "DOMAIN", Value: "example.test", Policy: "synthetic-secret-policy", Enabled: true}})
	if err == nil || !strings.Contains(err.Error(), "第 1 条") || strings.Contains(err.Error(), "synthetic-secret-policy") {
		t.Fatalf("unexpected sanitized diagnostic: %v", err)
	}
}
