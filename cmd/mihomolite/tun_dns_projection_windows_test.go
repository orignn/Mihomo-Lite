package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func tunDNSFixtureNode(t *testing.T, source string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(source), &doc); err != nil {
		t.Fatalf("synthetic YAML failed to parse: %v", err)
	}
	if len(doc.Content) != 1 {
		t.Fatal("synthetic YAML has no root")
	}
	return doc.Content[0]
}

func tunDNSFixtureProviders() map[string]any {
	return map[string]any{
		"domains":       map[string]any{"type": "file", "behavior": "domain", "format": "yaml", "path": "r0000"},
		"classical":     map[string]any{"type": "file", "behavior": "classical", "format": "text", "path": "r0001"},
		"extra/domains": map[string]any{"type": "file", "behavior": "domain", "format": "mrs", "path": "r0002"},
	}
}

func TestTunDNSProjectionAbsentKeepsFreshOwnedDefaults(t *testing.T) {
	want := map[string]any{
		"enable": true, "ipv6": false, "enhanced-mode": "fake-ip", "fake-ip-range": "198.18.0.1/16",
		"fake-ip-ttl":        tunDefaultFakeIPTTL,
		"fake-ip-filter":     defaultTunFakeIPFilter(),
		"use-system-hosts":   false,
		"default-nameserver": []string{"223.5.5.5", "1.0.0.1"},
		"nameserver":         []string{"https://doh.pub/dns-query", "tls://223.5.5.5:853"},
	}
	first, err := projectTunDNS(nil, nil, nil)
	if err != nil || !reflect.DeepEqual(first, want) {
		t.Fatal("absent DNS changed the TUN defaults")
	}
	first["nameserver"].([]string)[0] = "mutated"
	first["fake-ip-filter"].([]string)[0] = "mutated"
	second, err := projectTunDNS(nil, nil, nil)
	if err != nil || !reflect.DeepEqual(second, want) {
		t.Fatal("default resolver or fake-ip-filter slices share state")
	}
}

func TestTunDNSProjectionPreservesNativeSubscriptionSemantics(t *testing.T) {
	n := tunDNSFixtureNode(t, `
enable: false
ipv6: true
enhanced-mode: redir-host
fake-ip-range: 10.0.0.1/8
fake-ip-range6: fd00::1/64
listen: 0.0.0.0:53
listen-routing-mark: 7
use-hosts: true
use-system-hosts: false
prefer-h3: false
respect-rules: true
direct-nameserver-follow-policy: true
fallback-lazy-query: true
ipv6-timeout: 100
cache-algorithm: arc
cache-max-size: 4096
fake-ip-ttl: 60
default-nameserver: [223.5.5.5, 1.0.0.1]
nameserver: ['https://resolver.example/dns-query#Proxy%20A&disable-ipv6=true', 'https://backup.example/custom/dns#Proxy%20B']
direct-nameserver: [1.1.1.1, 8.8.8.8]
proxy-server-nameserver: [9.9.9.9, 8.8.4.4]
nameserver-policy:
  z.example: [1.1.1.1, 8.8.8.8]
  '+.a.example': [1.1.1.1, 8.8.8.8]
  '*.service.example': [1.1.1.1, 8.8.8.8]
  .suffix.example: [1.1.1.1, 8.8.8.8]
  'sub.*.example': [1.1.1.1, 8.8.8.8]
  '_ldap._tcp.example': [1.1.1.1, 8.8.8.8]
  'Exact.example,+.Other.example': [1.1.1.1, 8.8.8.8]
  'rule-set:domains,classical': [1.1.1.1, 8.8.8.8]
proxy-server-nameserver-policy:
  proxy.example: tls://9.9.9.9:853
fake-ip-filter-mode: blacklist
fake-ip-filter: ['rule-set:domains', 'rule-set:classical', 'rule-set:extra/domains']
`)
	out, err := projectTunDNS(n, map[string]bool{"Proxy A": true, "Proxy B": true}, tunDNSFixtureProviders())
	if err != nil {
		t.Fatal(err)
	}
	if out["enable"] != true || out["ipv6"] != false || out["enhanced-mode"] != "fake-ip" || out["fake-ip-range"] != "198.18.0.1/16" {
		t.Fatal("subscription changed TUN-owned DNS topology")
	}
	for _, key := range []string{"listen", "listen-routing-mark", "fake-ip-range6", "external-controller"} {
		if _, exists := out[key]; exists {
			t.Fatal("subscription DNS socket or foreign topology survived")
		}
	}
	for _, key := range []string{"use-hosts", "respect-rules", "direct-nameserver-follow-policy", "fallback-lazy-query"} {
		if out[key] != true {
			t.Fatalf("safe boolean %s was lost", key)
		}
	}
	if out["use-system-hosts"] != false || out["cache-algorithm"] != "arc" || out["fake-ip-ttl"] != 60 {
		t.Fatal("safe DNS options changed")
	}
	for _, key := range []string{"default-nameserver", "nameserver", "direct-nameserver", "proxy-server-nameserver"} {
		if len(out[key].([]string)) != 2 {
			t.Fatalf("resolver list %s was lost", key)
		}
	}
	policy := out["nameserver-policy"].(tunDNSPolicy)
	if len(policy) != 8 || policy[0].key != "z.example" || policy[7].key != "rule-set:domains,classical" {
		t.Fatal("policy values or original ordering were lost")
	}
	if !reflect.DeepEqual(out["fake-ip-filter"], []string{"rule-set:domains", "rule-set:classical", "rule-set:extra/domains"}) {
		t.Fatal("bound fake-IP exclusion identities were lost")
	}
	encoded, err := yaml.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	encodedNode := tunDNSFixtureNode(t, string(encoded))
	fields, err := tunReadMapping(encodedNode, "synthetic", nil)
	if err != nil {
		t.Fatal(err)
	}
	written := fields["nameserver-policy"]
	for i, entry := range policy {
		if written.Content[2*i].Value != entry.key {
			t.Fatal("YAML serialization reordered DNS policy")
		}
	}
	proxyPolicy := fields["proxy-server-nameserver-policy"]
	if proxyPolicy.Content[1].Kind != yaml.ScalarNode || proxyPolicy.Content[1].Value != "tls://9.9.9.9:853" {
		t.Fatal("scalar DNS policy changed its native type")
	}
	// No source node or slice is retained. Mutation of the consumed tree cannot
	// change the projected typed configuration.
	var mutate func(*yaml.Node)
	mutate = func(n *yaml.Node) {
		n.Value = "SOURCE_MUTATED"
		for _, child := range n.Content {
			mutate(child)
		}
	}
	mutate(n)
	after, err := yaml.Marshal(out)
	if err != nil || string(after) != string(encoded) {
		t.Fatal("projection retained original YAML nodes")
	}
}

func TestTunDNSProjectionResolverGrammar(t *testing.T) {
	policies := map[string]bool{"Proxy A": true, "DIRECT": true, "False policy": false, "RULES": true}
	safe := []string{
		"1.1.1.1", "1.1.1.1:5353", "udp://dns.example:53", "tcp://8.8.8.8:53", "tls://dns.example",
		"https://resolver.example/ordinary/custom-path", "https://resolver.example/dns%20query",
		"2606:4700:4700::1111", "tls://[2606:4700:4700::1111]:853",
		"https://resolver.example/dns-query#Proxy%20A", "1.1.1.1#DIRECT",
		"https://resolver.example/dns-query#h3=false&disable-ipv6=true&disable-qtype-65=true",
		"tls://9.9.9.9:853#name-cert-verify=dns.example&skip-cert-verify=false&disable-reuse=true",
		"udp://1.1.1.1#ecs=203.0.113.0/24&ecs-override=true",
	}
	for i, endpoint := range safe {
		if !tunDNSSafeEndpoint(endpoint, policies, false) {
			t.Fatalf("safe synthetic endpoint %d was rejected", i)
		}
	}
	unsafe := []string{
		"system", "system://", "dhcp://Ethernet", "file:///tmp/resolver", "C:\\resolver", "\\\\server\\resolver",
		"http://dns.example/dns-query", "quic://dns.example", "rcode://success", "tailscale://dns.example", "easytier://dns.example",
		"https://user:password@dns.example/dns-query", "https://user@dns.example/dns-query",
		"127.0.0.1", "127.1", "127.0.0.1.", "2130706433", "[::1]", "[::ffff:127.0.0.1]", "0.0.0.0",
		"169.254.1.1", "224.0.0.1", "198.18.0.1", "tcp://198.18.255.254:53", "[::ffff:198.18.0.1]",
		"localhost", "dns.localhost", "dns.local", "localhost.localdomain", "tls://[fe80::1%25Ethernet]:853",
		"https://dns.example/dns-query?token=SYNTHETIC_SECRET", "https://dns.example/dns-query?", "udp://1.1.1.1?interface=Ethernet",
		"https://dns.example/dns%2Fquery", "https://dns.example/%0d%0a", "https://dns.example/%5cwindows",
		"udp://dns.example/path", "tls://1.1.1.1/ignored", "tcp://1.1.1.1:", "1.1.1.1:0", "1.1.1.1:65536",
		"https://dns.example/dns-query#Ethernet", "https://dns.example/dns-query#False%20policy", "https://dns.example/dns-query#RULES",
		"https://dns.example/dns-query#Proxy%20A&DIRECT", "https://dns.example/dns-query#Proxy%20A%26Ethernet",
		"https://dns.example/dns-query#proxy=DIRECT", "https://dns.example/dns-query#interface=Ethernet",
		"https://dns.example/dns-query#h3=true&h3=false", "https://dns.example/dns-query#h3=yes",
		"https://dns.example/dns-query#skip-cert-verify=true", "https://dns.example/dns-query#disable-qtype-99999=true",
		"https://dns.example/dns-query#ecs=not-an-ip", "https://dns.example/dns-query#ecs-override=yes",
		"https://dns.example/dns-query#", "https://dns.example/dns-query#h3=false&",
	}
	for i, endpoint := range unsafe {
		if tunDNSSafeEndpoint(endpoint, policies, false) {
			t.Fatalf("unsafe synthetic endpoint %d survived", i)
		}
	}
	if tunDNSSafeEndpoint("https://bootstrap.example/dns-query", policies, true) {
		t.Fatal("bootstrap accepted a hostname dependency")
	}
	if !tunDNSSafeEndpoint("https://1.1.1.1/dns-query", policies, true) {
		t.Fatal("safe IP-based DoH bootstrap was lost")
	}
}

func TestTunDNSProjectionRejectsUnsupportedBehaviorAndMalformedYAML(t *testing.T) {
	cases := []string{
		"nameserver: [system]", "nameserver: []", "default-nameserver: []", "direct-nameserver: system", "nameserver: [7]",
		"nameserver: [1.1.1.1]\nnameserver: [8.8.8.8]", "nameserver: &alias [1.1.1.1]\ndirect-nameserver: *alias",
		"nameserver: !unsafe [1.1.1.1]", "nameserver: [!unsafe 1.1.1.1]", "listen: &alias '0.0.0.0:53'", "enable: !unsafe true",
		"ipv6: 'false'", "use-system-hosts: true", "use-hosts: yes", "cache-algorithm: disk", "cache-max-size: -1", "fake-ip-ttl: 99999999",
		"external-controller: 0.0.0.0:9090", "mystery-option: SYNTHETIC_SECRET", "respect-rules: true",
		"proxy-server-nameserver-policy: {proxy.example: 1.1.1.1}",
		"nameserver-policy: {example.test: [1.1.1.1], example.test: [8.8.8.8]}", "nameserver-policy: {example.test: []}",
		"nameserver-policy: {'geosite:cn': [1.1.1.1]}", "nameserver-policy: {'rule-set:missing': [1.1.1.1]}",
		"nameserver-policy: {'rule-set:domains:ignored': [1.1.1.1]}", "nameserver-policy: {'a..example': [1.1.1.1]}",
		"fake-ip-filter: ['geosite:cn']", "fake-ip-filter: ['rule-set:missing']", "fake-ip-filter: ['a*part.example']",
		"fake-ip-filter-mode: rule", "fake-ip-filter-mode: unknown", "fake-ip-filter: ['+.example.']",
		"fallback: [8.8.8.8]", "fallback: [8.8.8.8]\nfallback-filter: {geoip: true}",
		"fallback-filter: {geosite: [cn]}", "fallback-filter: {unknown: false}", "fallback-filter: {ipcidr: [bad]}",
	}
	for i, source := range cases {
		if _, err := projectTunDNS(tunDNSFixtureNode(t, source), nil, tunDNSFixtureProviders()); err == nil {
			t.Fatalf("unsafe synthetic DNS case %d survived", i)
		} else if strings.Contains(err.Error(), "SYNTHETIC_SECRET") || strings.Contains(err.Error(), "mystery-option") {
			t.Fatal("DNS diagnostic disclosed untrusted configuration")
		}
	}
	// Generic helpers assume parser-produced mappings. The independent
	// projector must additionally defend against odd hand-made Content.
	bad := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "listen"}}}
	if _, err := projectTunDNS(bad, nil, nil); err == nil {
		t.Fatal("odd mapping content survived")
	}
	aliased := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	aliased.Content = []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: "listen"}, {Kind: yaml.AliasNode, Alias: aliased}}
	if _, err := projectTunDNS(aliased, nil, nil); err == nil {
		t.Fatal("hand-made cyclic alias survived")
	}
}

func TestTunDNSProjectionPreservesNativeFallbackAndFilterOptions(t *testing.T) {
	out, err := projectTunDNS(tunDNSFixtureNode(t, `
fallback: [tcp://8.8.8.8:53]
fallback-filter:
  geoip: false
  geoip-code: CN
  ipcidr: [240.0.0.0/4, '2001:db8::/32']
  domain: ['+.example', '*.service.example']
  geosite: []
fake-ip-filter-mode: WhiteList
fake-ip-filter: ['+.example', 'rule-set:domains']
`), nil, tunDNSFixtureProviders())
	if err != nil {
		t.Fatal(err)
	}
	if out["fake-ip-filter-mode"] != "WhiteList" || len(out["fallback"].([]string)) != 1 || out["fallback-filter"].(map[string]any)["geoip"] != false {
		t.Fatal("native fallback/filter options were rewritten")
	}
	_, err = projectTunDNS(tunDNSFixtureNode(t, `
fake-ip-filter-mode: rule
fake-ip-filter: ['DOMAIN,service.example,real-ip', 'DOMAIN-SUFFIX,example,real-ip', 'RULE-SET,domains,real-ip', 'MATCH,fake-ip']
`), nil, tunDNSFixtureProviders())
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{"GEOIP,CN,real-ip", "GEOSITE,CN,real-ip", "RULE-SET,missing,real-ip", "MATCH,DIRECT", "DOMAIN,example,fake-ip,no-resolve"} {
		if tunDNSFilterRule(rule, tunDNSFixtureProviders()) {
			t.Fatal("unsupported fake-IP rule survived")
		}
	}
	providers := tunDNSFixtureProviders()
	providers["unsafe"] = map[string]any{"type": "http", "behavior": "domain", "format": "yaml", "url": "https://unbound.example/rules"}
	providers["ip-only"] = map[string]any{"type": "file", "behavior": "ipcidr", "format": "yaml", "path": "r0003"}
	for _, key := range []string{"unsafe", "ip-only"} {
		if tunDNSDomainReference("rule-set:"+key, providers, true) {
			t.Fatal("unbound or incompatible provider survived")
		}
	}
}

func TestTunDNSProjectionBounds(t *testing.T) {
	for _, limit := range []struct {
		field string
		max   int
		value string
	}{
		{"nameserver", tunDNSMaxEndpoints, "1.1.1.1"},
		{"fake-ip-filter", tunDNSMaxFilter, "example.test"},
	} {
		for _, extra := range []int{0, 1} {
			source := limit.field + ": [" + strings.TrimSuffix(strings.Repeat(limit.value+",", limit.max+extra), ",") + "]"
			_, err := projectTunDNS(tunDNSFixtureNode(t, source), nil, nil)
			if (extra == 0) != (err == nil) {
				t.Fatalf("%s did not enforce its exact bound", limit.field)
			}
		}
	}
	for _, extra := range []int{0, 1} {
		var source strings.Builder
		source.WriteString("nameserver-policy:\n")
		for i := 0; i < tunDNSMaxMapping+extra; i++ {
			fmt.Fprintf(&source, "  domain%d.example: 1.1.1.1\n", i)
		}
		_, err := projectTunDNS(tunDNSFixtureNode(t, source.String()), nil, nil)
		if (extra == 0) != (err == nil) {
			t.Fatal("DNS policy mapping did not enforce its exact bound")
		}
	}
	prefix := "https://resolver.example/"
	for _, extra := range []int{0, 1} {
		endpoint := prefix + strings.Repeat("x", tunDNSMaxString-len(prefix)+extra)
		_, err := projectTunDNS(tunDNSFixtureNode(t, "nameserver: ['"+endpoint+"']"), nil, nil)
		if (extra == 0) != (err == nil) {
			t.Fatal("resolver string did not enforce its exact bound")
		}
	}
}

func TestTunDNSHostsProjectionPreservesNativeTypedValues(t *testing.T) {
	n := tunDNSFixtureNode(t, `
service.example: 203.0.113.7
multi.example: [203.0.113.8, '2001:db8::8']
alias.example: target.example
alias-list.example: [target.example]
blackhole.example: [0.0.0.0]
blackhole6.example: ['::']
'+.suffix.example': [198.51.100.9]
`)
	out, err := projectTunHosts(n)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"service.example": "203.0.113.7", "multi.example": []string{"203.0.113.8", "2001:db8::8"},
		"alias.example": "target.example", "alias-list.example": []string{"target.example"},
		"blackhole.example": []string{"0.0.0.0"}, "blackhole6.example": []string{"::"},
		"+.suffix.example": []string{"198.51.100.9"},
	}
	if !reflect.DeepEqual(out, want) {
		t.Fatal("native typed hosts entries changed")
	}
	n.Content[1].Value = "MUTATED"
	if !reflect.DeepEqual(out, want) {
		t.Fatal("hosts retained source YAML")
	}
}

func TestTunDNSHostsProjectionRejectsLocalSideEffectsAndAliasCycles(t *testing.T) {
	cases := []string{
		"host.example: lan", "host.example: 127.0.0.1", "host.example: 198.18.0.1",
		"host.example: '::1'", "host.example: 'fe80::1%zone'", "host.example: file:///tmp/hosts", "host.example: 'C:\\hosts'",
		"host.example: [target.example, 1.1.1.1]", "host.example: []", "host.example: 12", "host.example: !unsafe 1.1.1.1",
		"host.example: 1.1.1.1\nhost.example: 8.8.8.8", "Host.example: 1.1.1.1\nhost.example: 8.8.8.8",
		"host.example: &value 1.1.1.1\nother.example: *value", "a.example: b.example\nb.example: a.example",
		"A.example: b.example\nB.example: a.example", "'*.example': a.example", "'+.example': a.example",
		"'+.example': 1.1.1.1\nexample: 8.8.8.8", "'a..example': 1.1.1.1",
	}
	for i, source := range cases {
		if _, err := projectTunHosts(tunDNSFixtureNode(t, source)); err == nil {
			t.Fatalf("unsafe synthetic hosts case %d survived", i)
		}
	}
	if _, err := projectTunHosts(tunDNSFixtureNode(t, "a.example: b.example\nb.example: c.example\nc.example: 1.1.1.1")); err != nil {
		t.Fatal("acyclic native hosts aliases were lost")
	}
}
