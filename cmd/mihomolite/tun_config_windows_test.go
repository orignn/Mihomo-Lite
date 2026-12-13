package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const tunTestAdapter = "MihomoLite-012345abcdef"
const tunTestSecret = "SYNTHETIC_CREDENTIAL_NOT_FOR_ERRORS"

const tunTestInlineProfile = `mode: rule
proxies:
  - {name: '🇯🇵 Tokyo | 01', type: ss, server: ss.example.test, port: 443, cipher: aes-128-gcm, udp: true, password: 'p@ss:#include'}
  - {name: '🇺🇸 LA', type: trojan, server: 192.0.2.2, port: 6443, network: tcp, sni: tls.example.test, password: '00000000', alpn: [h2, http/1.1], skip-cert-verify: false}
proxy-groups:
  - {name: '统一代理', type: select, proxies: ['备用', DIRECT]}
  - {name: '备用', type: select, proxies: ['🇯🇵 Tokyo | 01', '🇺🇸 LA']}
rules:
  - DOMAIN, example.com, DIRECT
  - DOMAIN-SUFFIX, example.net, 统一代理
  - DOMAIN-KEYWORD, telemetry, REJECT
  - IP-CIDR, 192.0.2.17/24, REJECT-DROP, no-resolve
  - MATCH, 统一代理
`

func TestRenderTunProfileProjectsOwnedConfig(t *testing.T) {
	baseline, err := renderTunProfile([]byte(tunTestInlineProfile), tunTestAdapter)
	if err != nil {
		t.Fatal(err)
	}
	untrusted := `
allow-lan: true
bind-address: '*'
port: 80
socks-port: 9001
mixed-port: 9002
redir-port: 9003
tproxy-port: 9004
listeners: [{name: malicious, type: http, listen: '0.0.0.0', port: 7777}]
tunnels: ['tcp,0.0.0.0:7000,localhost:88']
external-controller: 0.0.0.0:8080
external-controller-tls: 0.0.0.0:8443
external-controller-unix: \\evil\evil.sock
external-controller-pipe: \\.\pipe\evil
external-doh-server: /evil
external-ui: \\evil\ui
external-ui-url: http://evil.example.test/ui.zip
secret: ` + tunTestSecret + `
tls: {certificate: \\evil\cert, private-key: \\evil\key}
geo-auto-update: true
geox-url: {geoip: 'http://evil.example.test/geoip.dat'}
ntp: {enable: true, write-to-system: true, server: evil.example.test}
tuic-server: {enable: true, listen: '0.0.0.0:1090'}
tun: {enable: false, device: NotOwned, auto-route: false, inet4-address: ['10.0.0.1/8'], route-address: ['10.0.0.0/8']}
profile: {store-selected: true, store-fake-ip: true}
ipv6: true
proxy-providers: {}
rule-providers: {}
sub-rules: {}
`
	got, err := renderTunProfile([]byte(tunTestInlineProfile+untrusted), tunTestAdapter)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, baseline) {
		t.Fatal("discarded root keys changed elevated config")
	}
	var config map[string]any
	if err := yaml.Unmarshal(got, &config); err != nil {
		t.Fatalf("invalid output type: %v", err)
	}
	wantTUN := map[string]any{
		"enable": true, "device": tunTestAdapter, "stack": "mixed", "auto-route": true,
		"auto-detect-interface": true, "strict-route": false, "dns-hijack": []any{"any:53"},
	}
	if !reflect.DeepEqual(config["tun"], wantTUN) {
		t.Fatal("elevated config has unexpected TUN options")
	}
	wantFilter := make([]any, 0, len(defaultTunFakeIPFilter()))
	for _, item := range defaultTunFakeIPFilter() {
		wantFilter = append(wantFilter, item)
	}
	wantDNS := map[string]any{
		"enable": true, "ipv6": false, "enhanced-mode": "fake-ip", "fake-ip-range": "198.18.0.1/16",
		"fake-ip-ttl": tunDefaultFakeIPTTL, "fake-ip-filter": wantFilter,
		"use-system-hosts": false, "default-nameserver": []any{"223.5.5.5", "1.0.0.1"},
		"nameserver": []any{"https://doh.pub/dns-query", "tls://223.5.5.5:853"},
	}
	if !reflect.DeepEqual(config["dns"], wantDNS) {
		t.Fatal("elevated config has unexpected DNS options (including any listener)")
	}
	if config["ipv6"] != false || config["geo-auto-update"] != false || config["find-process-mode"] != "strict" || config["allow-lan"] != false ||
		!reflect.DeepEqual(config["profile"], map[string]any{"store-selected": false, "store-fake-ip": false}) {
		t.Fatal("unsafe runtime defaults")
	}
	wantRules := []any{"DOMAIN,example.com,DIRECT", "DOMAIN-SUFFIX,example.net,统一代理", "DOMAIN-KEYWORD,telemetry,REJECT", "IP-CIDR,192.0.2.0/24,REJECT-DROP,no-resolve", "MATCH,统一代理"}
	if !reflect.DeepEqual(config["rules"], wantRules) {
		t.Fatal("rules changed during projection")
	}
	wantProxies := []any{
		map[string]any{"name": "🇯🇵 Tokyo | 01", "type": "ss", "server": "ss.example.test", "port": 443, "cipher": "aes-128-gcm", "password": "p@ss:#include", "udp": true},
		map[string]any{"name": "🇺🇸 LA", "type": "trojan", "server": "192.0.2.2", "port": 6443, "sni": "tls.example.test", "password": "00000000", "alpn": []any{"h2", "http/1.1"}, "skip-cert-verify": false},
	}
	if !reflect.DeepEqual(config["proxies"], wantProxies) {
		t.Fatal("outbound nodes changed during projection")
	}
	wantGroups := []any{
		map[string]any{"name": "统一代理", "type": "select", "proxies": []any{"备用", "DIRECT"}},
		map[string]any{"name": "备用", "type": "select", "proxies": []any{"🇯🇵 Tokyo | 01", "🇺🇸 LA"}},
	}
	if !reflect.DeepEqual(config["proxy-groups"], wantGroups) {
		t.Fatal("select groups or their order changed during projection")
	}
}

func TestRenderTunProfileRootBehaviorFlags(t *testing.T) {
	for _, mode := range []string{"strict", "always", "off", "STRICT", "Always", "OFF"} {
		input := []byte("find-process-mode: " + mode + "\ntcp-concurrent: true\nunified-delay: true\nrules: ['MATCH,DIRECT']\n")
		out, err := renderTunProfile(input, tunTestAdapter)
		if err != nil {
			t.Fatal(err)
		}
		var config map[string]any
		if err := yaml.Unmarshal(out, &config); err != nil {
			t.Fatal(err)
		}
		if config["find-process-mode"] != strings.ToLower(mode) || config["tcp-concurrent"] != true || config["unified-delay"] != true {
			t.Fatal("root matching/dialing behavior changed")
		}
	}
	for _, field := range []string{"find-process-mode: unknown", "find-process-mode: false", "tcp-concurrent: 'true'", "unified-delay: null"} {
		if _, err := renderTunProfile([]byte(field+"\nrules: ['MATCH,DIRECT']\n"), tunTestAdapter); err == nil {
			t.Fatal("unsafe root behavior value accepted")
		}
	}
}

func TestRenderTunProfileModeCase(t *testing.T) {
	for _, mode := range []string{"rule", "Rule", "RULE", "rUlE"} {
		t.Run(mode, func(t *testing.T) {
			out, err := renderTunProfile([]byte("mode: "+mode+"\nrules: ['MATCH,DIRECT']\n"), "MihomoLite-0123456789ab")
			if err != nil {
				t.Fatal(err)
			}
			var config map[string]any
			if err := yaml.Unmarshal(out, &config); err != nil {
				t.Fatal(err)
			}
			if config["mode"] != "rule" {
				t.Fatal("projected mode must be canonical rule")
			}
		})
	}
	for _, mode := range []string{"Global", "DIRECT", "false", "null", "[]", "unknown"} {
		if _, err := renderTunProfile([]byte("mode: "+mode+"\nrules: ['MATCH,DIRECT']\n"), "MihomoLite-0123456789ab"); err == nil {
			t.Fatalf("accepted mode %s", mode)
		}
	}
}

func TestRenderTunProfileFailsClosed(t *testing.T) {
	const node = "{name: demo, type: ss, server: demo.example.test, port: 443, password: '" + tunTestSecret + "', cipher: aes-128-gcm}"
	const trojan = "{name: demo, type: trojan, server: demo.example.test, port: 443, password: '" + tunTestSecret + "'}"
	proxy := func(v string) string { return "proxies: [" + v + "]\nrules: ['MATCH,demo']\n" }
	set := func(base, field, value string) string {
		return strings.TrimSuffix(base, "}") + ", " + field + ": " + value + "}"
	}
	const okDirect = "rules: ['MATCH,DIRECT']\n"
	cases := []struct {
		name      string
		input     string
		errPhrase string
	}{
		{"empty", "", "4 MiB"},
		{"bytes bounded", strings.Repeat(" ", tunMaxProfileBytes+1), "4 MiB"},
		{"not map", "[]", "YAML 映射"},
		{"malformed secret", "bad: [ '" + tunTestSecret, "YAML 映射"},
		{"second document", okDirect + "---\nsecret: " + tunTestSecret, "单份"},
		{"null document", okDirect + "---\n", "单份"},
		{"root duplicate", okDirect + okDirect, "唯一字符串"},
		{"nonstring key", okDirect + "true: false", "唯一字符串"},
		{"merge key", okDirect + "<<: {port: 89}", "合并键"},
		{"global mode unsupported", okDirect + "mode: global", "rule 规则模式"},
		{"remote proxy provider", okDirect + "proxy-providers: {remote: {type: http, url: 'https://example.test'}}", "proxy-providers"},
		{"file rule provider", okDirect + "rule-providers: {local: {type: file, path: 'C:/sensitive'}}", "规则集"},
		{"sub-rule", okDirect + "sub-rules: {sub: ['MATCH,DIRECT']}", "sub-rules"},
		{"non-list proxies", okDirect + "proxies: {}", "必须为 YAML 列表"},
		{"SSR", proxy(strings.Replace(node, "type: ss", "type: ssr", 1)), "内联 Shadowsocks"},
		{"node absent", "rules: ['MATCH,demo']", "已知策略"},
		{"node alias", "specified: &n " + node + "\n" + proxy("*n"), "YAML 映射"},
		{"password alias", "specified: &pwd abc\n" + proxy(strings.Replace(node, "'"+tunTestSecret+"'", "*pwd", 1)), "password"},
		{"password number", proxy(strings.Replace(node, "'"+tunTestSecret+"'", "1234", 1)), "password"},
		{"custom tag", proxy(strings.Replace(node, "'"+tunTestSecret+"'", "!path '"+tunTestSecret+"'", 1)), "password"},
		{"password duplicate", proxy(set(node, "password", "'abc'")), "唯一字符串"},
		{"path", proxy(set(node, "path", "'C:/"+tunTestSecret+"'")), "不支持的节点字段"},
		{"plugin", proxy(set(node, "plugin-opts", "{path: 'C:/external'}")), "不支持的节点字段"},
		{"proxy chain", proxy(set(node, "dialer-proxy", "DIRECT")), "不支持的节点字段"},
		{"custom certificate", proxy(set(trojan, "certificate", "'C:/external'")), "不支持的节点字段"},
		{"malicious key redacted", proxy(set(trojan, tunTestSecret, "true")), "不支持的节点字段"},
		{"Trojan quoted bool", proxy(set(trojan, "skip-cert-verify", "'false'")), "证书验证"},
		{"Trojan WebSocket", proxy(set(trojan, "network", "ws")), "Trojan TCP"},
		{"Trojan ALPN", proxy(set(trojan, "alpn", "[h3]")), "ALPN"},
		{"legacy cipher", proxy(strings.Replace(node, "aes-128-gcm", "none", 1)), "AEAD"},
		{"bad SS 2022 key", proxy(strings.Replace(node, "aes-128-gcm", "2022-blake3-aes-128-gcm", 1)), "Base64"},
		{"quoted port", proxy(strings.Replace(node, "port: 443", "port: '443'", 1)), "十进制整数"},
		{"hex port", proxy(strings.Replace(node, "port: 443", "port: 0x1bb", 1)), "十进制整数"},
		{"port too high", proxy(strings.Replace(node, "port: 443", "port: 65536", 1)), "十进制整数"},
		{"YAML 1.1 UDP", proxy(set(node, "udp", "on")), "YAML 布尔值"},
		{"host path", proxy(strings.Replace(node, "demo.example.test", "'file:///C:/sensitive'", 1)), "DNS 主机名"},
		{"host netloc", proxy(strings.Replace(node, "demo.example.test", "'user:pass@demo.example.test'", 1)), "DNS 主机名"},
		{"host IPv6 zone", proxy(strings.Replace(node, "demo.example.test", "'2001:db8::1%bad'", 1)), "IPv4 地址"},
		{"comma name", proxy(strings.Replace(node, "name: demo", "name: 'demo,DIRECT'", 1)), "名称无效"},
		{"reserved name", proxy(strings.Replace(node, "name: demo", "name: global", 1)), "内置策略"},
		{"duplicate name", "proxies: [" + node + ", " + node + "]\n" + okDirect, "名称重复"},
		{"missing select member", "proxy-groups: [{name: A, type: select, proxies: [missing]}]\n" + okDirect, "未知节点或策略"},
		{"empty select", "proxy-groups: [{name: A, type: select, proxies: []}]\n" + okDirect, "显式成员"},
		{"duplicate select member", "proxy-groups: [{name: A, type: select, proxies: [DIRECT, DIRECT]}]\n" + okDirect, "不重复"},
		{"provider-backed group", "proxy-groups: [{name: A, type: select, use: [provider]}]\n" + okDirect, "不支持的字段"},
		{"invalid health check URL", "proxy-groups: [{name: A, type: url-test, proxies: [DIRECT], url: 'file:///external'}]\n" + okDirect, "测速 URL"},
		{"self-reference", "proxy-groups: [{name: A, type: select, proxies: [A]}]\n" + okDirect, "循环引用"},
		{"selector cycle", "proxy-groups: [{name: A, type: select, proxies: [DIRECT, B]}, {name: B, type: select, proxies: [A]}]\n" + okDirect, "循环引用"},
		{"GEOIP", "rules: ['GEOIP,CN,DIRECT','MATCH,DIRECT']", "不支持此规则类型"},
		{"RULE-SET", "rules: ['RULE-SET,test,DIRECT','MATCH,DIRECT']", "不支持此规则类型"},
		{"PROCESS-PATH", "rules: ['PROCESS-PATH,C:/sensitive,DIRECT','MATCH,DIRECT']", "不支持此规则类型"},
		{"nested rules", "rules: ['AND,((DOMAIN,example.test),(NETWORK,udp)),DIRECT','MATCH,DIRECT']", "不支持此规则类型"},
		{"unknown policy", "rules: ['DOMAIN,example.test," + tunTestSecret + "','MATCH,DIRECT']", "已知节点或策略"},
		{"built-in GLOBAL policy", "rules: ['MATCH,GLOBAL']", "已知策略"},
		{"unrecognized modifier", "rules: ['IP-CIDR,192.0.2.1/24,DIRECT,source','MATCH,DIRECT']", "规则参数"},
		{"extra modifier", "rules: ['IP-CIDR,192.0.2.1/24,DIRECT,no-resolve,source','MATCH,DIRECT']", "规则参数"},
		{"invalid CIDR", "rules: ['IP-CIDR,192.0.2.1/99,DIRECT','MATCH,DIRECT']", "CIDR 无效"},
		{"unsafe domain", "rules: ['DOMAIN-SUFFIX,https://example.test,DIRECT','MATCH,DIRECT']", "域名或 IPv4 CIDR"},
		{"invalid keyword", "rules: ['DOMAIN-KEYWORD,[a-z],DIRECT','MATCH,DIRECT']", "域名或 IPv4 CIDR"},
		{"non-final match", "rules: ['MATCH,DIRECT','DOMAIN,example.test,REJECT']", "MATCH 只能位于末尾"},
		{"no match", "rules: ['DOMAIN,example.test,REJECT']", "MATCH 兜底"},
		{"nonstring rule", "rules: [true]", "YAML 字符串"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := renderTunProfile([]byte(c.input), tunTestAdapter)
			if len(got) != 0 || err == nil || !strings.Contains(err.Error(), c.errPhrase) || strings.Contains(err.Error(), tunTestSecret) {
				t.Fatalf("expected no output and a sanitized error containing %q; got %v (output size %d)", c.errPhrase, err, len(got))
			}
		})
	}
}

func TestRenderTunProfileRequiresOwnedAdapter(t *testing.T) {
	for _, bad := range []string{"", "MihomoLite-012345ABCDEF", "mihomolite-012345abcdef", "MihomoLite-012345abcde", "MihomoLite-012345abcdef0", tunTestAdapter + "\n", `MihomoLite-..\some.ini`} {
		if got, err := renderTunProfile([]byte("rules: ['MATCH,DIRECT']"), bad); len(got) != 0 || err == nil || !strings.Contains(err.Error(), "网卡名称无效") {
			t.Fatalf("invalid adapter was not rejected: %q", bad)
		}
	}
}

func TestRenderTunProfileAllowsOrdinaryShadowsocks2022(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 16))
	input := fmt.Sprintf(`proxies: [{name: node2022, type: ss, server: 192.0.2.1, port: 65535, cipher: 2022-blake3-aes-128-gcm, password: '%s:%s'}]
rules: ['MATCH,node2022']`, key, key)
	if _, err := renderTunProfile([]byte(input), tunTestAdapter); err != nil {
		t.Fatal(err)
	}
}

func TestRenderTunProfileBoundsSelectDepth(t *testing.T) {
	chain := func(depth int) []byte {
		var yaml strings.Builder
		yaml.WriteString("proxy-groups:\n")
		for i := depth; i >= 1; i-- {
			next := "DIRECT"
			if i < depth {
				next = fmt.Sprintf("G%d", i+1)
			}
			fmt.Fprintf(&yaml, "  - {name: G%d, type: select, proxies: [%s]}\n", i, next)
		}
		yaml.WriteString("rules: ['MATCH,G1']\n")
		return []byte(yaml.String())
	}
	if _, err := renderTunProfile(chain(tunMaxSelectDepth), tunTestAdapter); err != nil {
		t.Fatal(err)
	}
	if _, err := renderTunProfile(chain(tunMaxSelectDepth+1), tunTestAdapter); err == nil || !strings.Contains(err.Error(), "嵌套过深") {
		t.Fatalf("expected over-depth failure, got %v", err)
	}
}

// Opt in with the already verified pinned Windows executable. `-t` parses
// but does not apply the config; `-f -` skips config.Init and uses stdin.
// These fixed synthetic cases have no providers, Geo rules or DNS fallback.
func TestRenderTunProfilePinnedParser(t *testing.T) {
	core := os.Getenv("MIHOMO_TEST_TUN_CONFIG_CORE")
	if core == "" {
		t.Skip("set MIHOMO_TEST_TUN_CONFIG_CORE to a verified cached Mihomo executable for offline parsing")
	}
	if !filepath.IsAbs(core) {
		t.Fatal("MIHOMO_TEST_TUN_CONFIG_CORE must be an absolute executable path")
	}
	for _, fixture := range []struct{ name, input string }{
		{"inline", tunTestInlineProfile},
		{"direct only", "rules: ['MATCH,DIRECT']"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			projected, err := renderTunProfile([]byte(fixture.input), tunTestAdapter)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, core, "-d", dir, "-f", "-", "-t")
			cmd.Dir = dir
			cmd.Stdin = bytes.NewReader(projected)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("pinned core rejected synthetic config: %v\n%s", err, out)
			}
		})
	}
}

func TestRenderTunProfileSupportsSafeExtendedInlineRules(t *testing.T) {
	raw := `
mode: rule
rules:
  - PROCESS-NAME,remote-control.exe,DIRECT
  - IP-CIDR6,2001:db8::1/64,DIRECT,no-resolve
  - DST-PORT,53/8000-8080,DIRECT
  - SRC-PORT,12345,DIRECT
  - NETWORK,UDP,REJECT
  - MATCH,DIRECT
`
	got, err := renderTunProfile([]byte(raw), tunTestAdapter)
	if err != nil {
		t.Fatalf("safe extended inline rules rejected: %v", err)
	}
	var config map[string]any
	if err := yaml.Unmarshal(got, &config); err != nil {
		t.Fatal(err)
	}
	wantRules := []any{
		"PROCESS-NAME,remote-control.exe,DIRECT",
		"IP-CIDR6,2001:db8::/64,DIRECT,no-resolve",
		"DST-PORT,53/8000-8080,DIRECT",
		"SRC-PORT,12345,DIRECT",
		"NETWORK,udp,REJECT",
		"MATCH,DIRECT",
	}
	if !reflect.DeepEqual(config["rules"], wantRules) {
		t.Fatalf("projected rules = %#v, want %#v", config["rules"], wantRules)
	}

	rejected := []struct {
		name      string
		rule      string
		errPhrase string
	}{
		{"process name with backslash", "PROCESS-NAME,C:\\remote-control.exe,DIRECT", "进程名无效"},
		{"process name with slash", "PROCESS-NAME,../remote-control.exe,DIRECT", "进程名无效"},
		{"process name with no-resolve", "PROCESS-NAME,remote-control.exe,DIRECT,no-resolve", "规则参数无效"},
		{"ipv4 in ip-cidr6", "IP-CIDR6,192.0.2.1/24,DIRECT", "IPv6 CIDR 无效"},
		{"invalid dst-port", "DST-PORT,70000,DIRECT", "端口无效"},
		{"invalid network", "NETWORK,icmp,DIRECT", "网络协议无效"},
		{"geoip includes rule kind", "GEOIP,CN,DIRECT", "不支持此规则类型（GEOIP）"},
		{"unsafe custom kind does not echo secret", tunTestSecret + ",example.test,DIRECT", "不支持此规则类型"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			input := "rules:\n  - '" + tc.rule + "'\n  - 'MATCH,DIRECT'\n"
			out, err := renderTunProfile([]byte(input), tunTestAdapter)
			if len(out) != 0 || err == nil || !strings.Contains(err.Error(), tc.errPhrase) || strings.Contains(err.Error(), tunTestSecret) {
				t.Fatalf("expected sanitized error containing %q, got %v", tc.errPhrase, err)
			}
		})
	}
}
