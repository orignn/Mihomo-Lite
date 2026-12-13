package main

import (
	"context"
	"fmt"
	"testing"
)

func TestPreflightTunResourceDNSBindings(t *testing.T) {
	for _, tc := range []struct {
		name, behavior, dns string
		valid               bool
	}{
		{"policy-bound", "domain", "nameserver-policy: {'rule-set:domains': [8.8.8.8]}", true},
		{"policy-missing", "domain", "nameserver-policy: {'rule-set:missing': [8.8.8.8]}", false},
		{"filter-bound", "domain", "fake-ip-filter: ['rule-set:domains']", true},
		{"filter-missing", "domain", "fake-ip-filter: ['rule-set:missing']", false},
		{"policy-wrong-behavior", "ipcidr", "nameserver-policy: {'rule-set:domains': [8.8.8.8]}", false},
		{"unbound-interface-ref", "domain", "nameserver: ['https://resolver.example.test/dns-query#Ethernet']", false},
		{"checked-fragment-tail", "domain", "nameserver: ['https://resolver.example.test/dns-query#disable-qtype-65=true&Ethernet']", false},
		{"builtin-proxy-ref", "domain", "nameserver: ['https://resolver.example.test/dns-query#DIRECT']", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(fmt.Sprintf("mode: rule\nrule-providers:\n  domains: {type: http, behavior: %s, format: mrs, path: './ruleset/domains.mrs', url: 'https://rules.example.test/domains.mrs'}\nrules: ['RULE-SET,domains,DIRECT', 'MATCH,DIRECT']\ndns:\n  default-nameserver: [1.1.1.1]\n  %s\n", tc.behavior, tc.dns))
			err := preflightTunResourceConfig(raw)
			if tc.valid && err != nil {
				t.Fatalf("valid typed DNS binding rejected: %v", err)
			}
			if !tc.valid && err == nil {
				t.Fatal("unsafe or unbound DNS passed the before-fetch preflight")
			}
		})
	}
}

func TestTunDNSFragmentTailAfterValidOption(t *testing.T) {
	policies := map[string]bool{"DIRECT": true, "Proxy A": true}
	for _, tc := range []struct {
		tail  string
		valid bool
	}{
		{"Ethernet", false}, {"skip-cert-verify=true", false}, {"RULES", false},
		{"disable-qtype-65=false", false}, {"Proxy%20A&DIRECT", false}, {"unknown-option=true", false},
		{"Proxy%20A", true}, {"DIRECT", true}, {"skip-cert-verify=false", true},
	} {
		endpoint := "https://resolver.example.test/dns-query#disable-qtype-65=true&" + tc.tail
		if tunDNSSafeEndpoint(endpoint, policies, false) != tc.valid {
			t.Errorf("safe leading option bypassed or overrejected fragment tail: %s", tc.tail)
		}
	}
}

func TestRenderTunSnapshotIndependentlyRejectsBadDNSBinding(t *testing.T) {
	ctx := context.Background()
	for _, reference := range []string{"domains", "missing"} {
		raw := []byte(fmt.Sprintf("mode: rule\nrule-providers:\n  domains: {type: http, behavior: domain, format: text, path: './ruleset/domains.list', url: 'https://rules.example.test/domains.list'}\nrules: ['RULE-SET,domains,DIRECT', 'MATCH,DIRECT']\ndns: {fake-ip-filter: ['rule-set:%s']}\n", reference))
		bundle, err := prepareTunResourceBundle(ctx, raw, func(context.Context, string) ([]byte, error) { return []byte("+.example.test\n"), nil })
		if err != nil {
			t.Fatal(err)
		}
		config, resources, err := unpackTunResourceBundle(bundle)
		if err != nil {
			t.Fatal(err)
		}
		_, err = renderTunProfileResources(config, "MihomoLite-0123456789ab", resources)
		if reference == "domains" && err != nil {
			t.Fatal(err)
		}
		if reference == "missing" && err == nil {
			t.Fatal("helper projection accepted an unbound DNS resource independently of preflight")
		}
	}
}
