package main

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const tunProjectionVLESS = `{name: synthetic, type: vless, server: node.example.test, port: 443, uuid: '01234567-89ab-cdef-0123-456789abcdef', tls: true, network: tcp, servername: tls.example.test, flow: xtls-rprx-vision, encryption: none, skip-cert-verify: true, client-fingerprint: chrome, udp: true, reality-opts: {public-key: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA', short-id: 'abcd'}}`

func tunProjectionTestNode(t *testing.T, input string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if yaml.Unmarshal([]byte(input), &n) != nil || len(n.Content) != 1 {
		t.Fatal("bad synthetic test fixture")
	}
	return n.Content[0]
}

func tunProjectionFixture() string {
	var b strings.Builder
	b.WriteString("proxies:\n")
	for i := 0; i < 27; i++ {
		fmt.Fprintf(&b, " - %s\n", strings.Replace(tunProjectionVLESS, "name: synthetic", fmt.Sprintf("name: synthetic-%02d", i), 1))
	}
	b.WriteString("proxy-groups:\n - {name: main, type: select, proxies: [auto, COMPATIBLE], include-all: true, hidden: false, icon: 'https://icons.example.test/a.svg'}\n - {name: auto, type: url-test, include-all-proxies: true, filter: 'synthetic-0[0-9]`2[0-6]', exclude-filter: '26$', url: 'https://check.example.test/generate_204', interval: 300, lazy: true, tolerance: 50}\n - {name: backup, type: fallback, proxies: [main], url: 'http://check.example.test/', interval: 0, lazy: false}\n - {name: balance, type: load-balance, include-all: true, strategy: sticky-sessions}\nrules: ['MATCH,main']\n")
	return b.String()
}

func TestTunProjectionVLESSFields(t *testing.T) {
	n := tunProjectionTestNode(t, tunProjectionVLESS)
	got, err := tunProjectProxy(n, "synthetic node")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := n.Decode(&want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("VLESS semantics changed during projection")
	}
	for _, flow := range []string{"xtls-rprx-vision", "xtls-rprx-vision-udp443", ""} {
		input := strings.Replace(tunProjectionVLESS, "flow: xtls-rprx-vision", "flow: '"+flow+"'", 1)
		if _, err := tunProjectProxy(tunProjectionTestNode(t, input), "node"); err != nil {
			t.Fatal(err)
		}
	}
	for _, input := range []string{
		strings.Replace(tunProjectionVLESS, "network: tcp", "network: ws", 1),
		strings.Replace(tunProjectionVLESS, "tls: true", "tls: false", 1),
		strings.Replace(tunProjectionVLESS, "encryption: none", "encryption: unsupported", 1),
		strings.Replace(tunProjectionVLESS, "skip-cert-verify: true", "skip-cert-verify: 'true'", 1),
		strings.Replace(tunProjectionVLESS, "short-id: 'abcd'", "short-id: 'abc'", 1),
		strings.Replace(tunProjectionVLESS, "short-id: 'abcd'", "short-id: 1234", 1),
		strings.Replace(tunProjectionVLESS, "public-key: 'AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'", "public-key: 'broken'", 1),
		strings.Replace(tunProjectionVLESS, "client-fingerprint: chrome", "client-fingerprint: unknown", 1),
		strings.Replace(tunProjectionVLESS, "uuid: '01234567-89ab-cdef-0123-456789abcdef'", "uuid: 'invalid'", 1),
	} {
		if _, err := tunProjectProxy(tunProjectionTestNode(t, input), "node"); err == nil {
			t.Fatal("invalid synthetic VLESS accepted")
		}
	}
	for _, field := range []string{"plugin", "plugin-opts", "certificate", "private-key", "dialer-proxy", "ws-opts", "unknown"} {
		input := strings.TrimSuffix(tunProjectionVLESS, "}") + ", " + field + ": 'SYNTHETIC_SECRET'}"
		_, err := tunProjectProxy(tunProjectionTestNode(t, input), "node")
		if err == nil || strings.Contains(err.Error(), "SYNTHETIC_SECRET") {
			t.Fatal("unsafe field accepted or error leaked its value")
		}
	}
}

func TestTunProjectionNodePreservation(t *testing.T) {
	for _, host := range []string{"node.example.test", "192.0.2.9", "2001:db8::1"} {
		for _, kind := range []string{"vless", "trojan"} {
			input := strings.Replace(tunProjectionVLESS, "node.example.test", host, 1)
			if kind == "trojan" {
				input = fmt.Sprintf("{name: synthetic, type: trojan, server: '%s', port: 443, password: 'synthetic-password', skip-cert-verify: true}", host)
			}
			got, err := tunProjectProxy(tunProjectionTestNode(t, input), "node")
			if err != nil {
				t.Fatal(err)
			}
			if got["server"] != host || got["skip-cert-verify"] != true {
				t.Fatal("host or certificate policy changed")
			}
		}
	}
	for _, switches := range []string{"include-all: true", "include-all-proxies: true"} {
		got, err := tunProjectSelector(tunProjectionTestNode(t, "{name: G, type: url-test, "+switches+"}"), "group")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := got["url"]; ok {
			t.Fatal("projection replaced upstream default URL")
		}
	}
}

func TestTunProjectionGroupSemantics(t *testing.T) {
	for _, kind := range []string{"select", "url-test", "fallback", "load-balance"} {
		input := fmt.Sprintf("{name: synthetic, type: %s, include-all: true, include-all-proxies: false, include-all-providers: false, filter: 'testx`y', exclude-filter: 'z', hidden: true, icon: 'https://icons.example.test/i.svg', url: 'https://check.example.test/', interval: 300, lazy: false}", kind)
		n := tunProjectionTestNode(t, input)
		got, err := tunProjectSelector(n, "group")
		if err != nil {
			t.Fatal(err)
		}
		var want map[string]any
		_ = n.Decode(&want)
		if !reflect.DeepEqual(got, want) {
			t.Fatal("group options changed or include-all was rewritten")
		}
	}
	for _, input := range []string{
		"{name: G, type: select, proxies: []}",
		"{name: G, type: select, include-all-providers: true}",
		"{name: G, type: select, include-all: 'true'}",
		"{name: G, type: select, proxies: [DIRECT], filter: '['}",
		"{name: G, type: url-test, proxies: [DIRECT], interval: -1}",
		"{name: G, type: url-test, proxies: [DIRECT], tolerance: 65536}",
		"{name: G, type: select, proxies: [DIRECT], tolerance: 5}",
		"{name: G, type: fallback, proxies: [DIRECT], url: 'file:///sensitive'}",
		"{name: G, type: load-balance, proxies: [DIRECT], strategy: invalid}",
		"{name: G, type: select, proxies: [DIRECT], use: [provider]}",
		"{name: G, type: select, proxies: [DIRECT], unknown: true}",
	} {
		if _, err := tunProjectSelector(tunProjectionTestNode(t, input), "group"); err == nil {
			t.Fatal("invalid synthetic group accepted")
		}
	}
	groups := []map[string]any{{"name": "G", "type": "select", "include-all": true}, {"name": "H", "type": "fallback", "proxies": []string{"G", "COMPATIBLE", "PASS", "PASS-RULE"}}}
	if err := tunCheckSelectorGraph(groups, map[string]bool{"G": true, "H": true}); err != nil {
		t.Fatal(err)
	}
	groups[0]["proxies"] = []string{"H"}
	if tunCheckSelectorGraph(groups, map[string]bool{"G": true, "H": true}) == nil {
		t.Fatal("cross-type group cycle accepted")
	}
	groups[0]["proxies"] = []string{"missing"}
	if tunCheckSelectorGraph(groups, map[string]bool{"G": true, "H": true}) == nil {
		t.Fatal("unknown explicit member accepted")
	}
}

func TestTunProjection27Nodes(t *testing.T) {
	out, err := renderTunProfile([]byte(tunProjectionFixture()), tunTestAdapter)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = yaml.Unmarshal(out, &got)
	if len(got["proxies"].([]any)) != 27 || len(got["proxy-groups"].([]any)) != 4 {
		t.Fatal("projection lost synthetic nodes or groups")
	}
}

// Private audit deliberately reports counts only; neither source values nor
// parser errors containing real names may enter test output.
func TestTunProjectionPrivateFields(t *testing.T) {
	path := os.Getenv("MIHOMO_TEST_TUN_PROJECTION_PRIVATE")
	if path == "" {
		t.Skip("requires opt-in private fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("private fixture unavailable")
	}
	var doc yaml.Node
	if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) != 1 {
		t.Fatal("private fixture invalid")
	}
	root, err := tunReadMapping(doc.Content[0], "private input", nil)
	if err != nil {
		t.Fatal("private root invalid")
	}
	counts := []int{0, 0}
	policies := map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true}
	var groups []map[string]any
	for i, key := range []string{"proxies", "proxy-groups"} {
		values, err := tunReadSequence(root[key], "private entries", tunMaxProxies)
		if err != nil {
			t.Fatal("private entries invalid")
		}
		for j, n := range values {
			var got map[string]any
			if i == 0 {
				got, err = tunProjectProxy(n, "private node")
			} else {
				got, err = tunProjectSelector(n, "private group")
			}
			if err != nil {
				fields, _ := tunReadMapping(n, "private", nil)
				host, _ := tunReadString(fields["server"], 253)
				ip, _ := netip.ParseAddr(host)
				t.Fatalf("private projection rejected category %d entry %d (IPv6=%t DNS=%t): %v", i+1, j+1, ip.Is6(), tunDNSName(host), err)
			}
			var want, normalized map[string]any
			encoded, marshalErr := yaml.Marshal(got)
			if n.Decode(&want) != nil || marshalErr != nil || yaml.Unmarshal(encoded, &normalized) != nil || !reflect.DeepEqual(normalized, want) {
				t.Fatalf("private field semantics differ in category %d entry %d", i+1, j+1)
			}
			counts[i]++
			policies[got["name"].(string)] = true
			if i == 1 {
				groups = append(groups, got)
			}
		}
	}
	if err := tunCheckSelectorGraph(groups, policies); err != nil {
		for i, g := range groups {
			list, _ := g["proxies"].([]string)
			for j, v := range list {
				if !policies[v] && v != "COMPATIBLE" {
					t.Logf("unknown private reference group %d member %d: builtin-pass=%t builtin-pass-rule=%t builtin-global=%t", i+1, j+1, v == "PASS", v == "PASS-RULE", v == "GLOBAL")
				}
			}
		}
		t.Fatalf("private group graph invalid: %v", err)
	}
	t.Logf("private field semantics preserved: %d nodes, %d groups", counts[0], counts[1])
}

func TestTunProjectionPinnedParser(t *testing.T) {
	core := os.Getenv("MIHOMO_TEST_TUN_CONFIG_CORE")
	if core == "" {
		t.Skip("requires verified cached core")
	}
	if !filepath.IsAbs(core) {
		t.Fatal("core path must be absolute")
	}
	for _, input := range []string{tunProjectionFixture(), "proxy-groups: [{name: empty, type: select, include-all: true}]\nrules: ['MATCH,empty']", "proxy-groups: [{name: builtin, type: select, proxies: [PASS, PASS-RULE, COMPATIBLE]}]\nrules: ['MATCH,builtin']"} {
		out, err := renderTunProfile([]byte(input), tunTestAdapter)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, core, "-d", dir, "-f", "-", "-t")
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(out)
		raw, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("fixed core rejected synthetic projection: %v\n%s", err, raw)
		}
	}
}
