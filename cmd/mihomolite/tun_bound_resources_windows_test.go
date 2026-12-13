package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"gopkg.in/yaml.v3"
	"strings"
	"testing"
)

func TestTunBoundResourceProjection(t *testing.T) {
	raw := []byte("mode: Rule\nrule-providers:\n  domains: {type: http, behavior: domain, format: text, url: 'https://rules.example.test/domains', path: './ruleset/untrusted.list'}\nrules: ['RULE-SET,domains,DIRECT,no-resolve', 'MATCH,REJECT']\n")
	bundle, err := prepareTunResourceBundle(context.Background(), raw, func(context.Context, string) ([]byte, error) { return []byte("+.example.test\n.example.org\n"), nil })
	if err != nil {
		t.Fatal(err)
	}
	config, resources, err := unpackTunResourceBundle(bundle)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderTunProfileResources(config, "MihomoLite-0123456789ab", resources)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "https://rules.example.test") || strings.Contains(string(out), "ruleset/untrusted") {
		t.Fatal("resource location crossed privilege boundary")
	}
	var parsed map[string]any
	if yaml.Unmarshal(out, &parsed) != nil {
		t.Fatal("invalid output")
	}
	rules := parsed["rules"].([]any)
	if rules[0] != "RULE-SET,domains,DIRECT,no-resolve" || rules[1] != "MATCH,REJECT" {
		t.Fatal("rule semantics changed")
	}
	if _, err := renderTunProfile(config, "MihomoLite-0123456789ab"); err == nil {
		t.Fatal("file input accepted without resource snapshot")
	}
	resources[0].Data = []byte("mutated")
	if _, err := renderTunProfileResources(config, "MihomoLite-0123456789ab", resources); err == nil {
		t.Fatal("mutated resource accepted")
	}
	sum := sha256.Sum256(resources[0].Data)
	resources[0].SHA256 = hex.EncodeToString(sum[:])
	resources[0].ID = "../escape"
	if _, err := renderTunProfileResources(config, "MihomoLite-0123456789ab", resources); err == nil {
		t.Fatal("unsafe ID accepted")
	}
}
