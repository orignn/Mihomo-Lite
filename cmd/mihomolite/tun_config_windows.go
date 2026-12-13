package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

var tunAdapterPattern = regexp.MustCompile(`\AMihomoLite-[0-9a-f]{12}\z`)
var tunDNSLabelPattern = regexp.MustCompile(`\A[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\z`)
var tunDomainKeywordPattern = regexp.MustCompile(`\A[a-zA-Z0-9._-]{1,253}\z`)
var tunDecimalPattern = regexp.MustCompile(`\A[1-9][0-9]{0,4}\z`)
var tunRuleKindPattern = regexp.MustCompile(`\A[A-Z0-9-]{1,32}\z`)

const (
	tunMaxProfileBytes = 4 << 20
	tunMaxProxies      = 4096
	tunMaxGroups       = 256
	tunMaxRules        = 32768
	tunMaxSelectDepth  = 32
)

// renderTunProfile is the privilege boundary: both preflight and the elevated
// helper call it on the merged input, never on a previously rendered config.
// Only freshly constructed values reach the elevated core. In particular the
// upstream default DNS listen is empty: DNS is served only inside the TUN.
func renderTunProfile(content []byte, adapter string) ([]byte, error) {
	return renderTunProfileResources(content, adapter, nil)
}

func renderTunProfileResources(content []byte, adapter string, resources []tunRuleResource) ([]byte, error) {
	if !tunAdapterPattern.MatchString(adapter) {
		return nil, errors.New("TUN 网卡名称无效（必须由启动器生成）")
	}
	if len(content) == 0 || len(content) > tunMaxProfileBytes {
		return nil, errors.New("TUN 配置为空或超过 4 MiB")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	var doc, extra yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || decoder.Decode(&extra) != io.EOF {
		// Never return YAML parser errors: they can include subscriber data.
		return nil, errors.New("TUN 配置必须是单份有效的 YAML 映射")
	}
	root, err := tunReadMapping(doc.Content[0], "TUN 配置", nil)
	if err != nil {
		return nil, err
	}
	// These affect how rules and policies resolve; silently dropping nonempty
	// definitions would change policy. TUN/listeners/API/UI are never passed
	// through; DNS/hosts and the allowed root behavior flags are typed below.
	for _, key := range []string{"proxy-providers", "sub-rules"} {
		v := root[key]
		if v != nil && (v.Kind != yaml.MappingNode || v.ShortTag() != "!!map" || len(v.Content) != 0) {
			return nil, fmt.Errorf("TUN 不支持此根字段：%s（请移除外部控制、其他入站或额外网络行为）", key)
		}
	}
	if mode := root["mode"]; mode != nil {
		if value, ok := tunReadString(mode, 16); !ok || !strings.EqualFold(value, "rule") {
			return nil, errors.New("TUN 仅支持 rule 规则模式")
		}
	}

	// Pinned Mihomo defaults to strict: disabling discovery would silently make
	// PROCESS-NAME/PROCESS-PATH provider rules inert even though -t accepts them.
	processMode := "strict"
	if n := root["find-process-mode"]; n != nil {
		value, ok := tunReadString(n, 16)
		processMode = strings.ToLower(value)
		if !ok || !tunStringIn(processMode, []string{"strict", "always", "off"}) {
			return nil, errors.New("TUN find-process-mode 必须为 strict、always 或 off")
		}
	}
	policies := map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true, "COMPATIBLE": true, "PASS": true, "PASS-RULE": true}
	var proxies, groups []map[string]any
	for _, block := range []struct {
		key   string
		label string
		max   int
		out   *[]map[string]any
		parse func(*yaml.Node, string) (map[string]any, error)
	}{
		{"proxies", "TUN 节点", tunMaxProxies, &proxies, tunProjectProxy},
		{"proxy-groups", "TUN 策略组", tunMaxGroups, &groups, tunProjectSelector},
	} {
		if root[block.key] == nil {
			continue
		}
		list, err := tunReadSequence(root[block.key], block.label, block.max)
		if err != nil {
			return nil, err
		}
		for i, element := range list {
			label := fmt.Sprintf("%s第 %d 项", block.label, i+1)
			projected, err := block.parse(element, label)
			if err != nil {
				return nil, err
			}
			name := projected["name"].(string)
			if policies[name] {
				return nil, fmt.Errorf("%s：节点或策略名称重复", label)
			}
			policies[name] = true
			*block.out = append(*block.out, projected)
		}
	}
	if err := validateTunGroupRegexBudget(groups, len(proxies)); err != nil {
		return nil, errors.New("TUN 策略组筛选正则超过整份配置的安全工作限额")
	}
	if err := tunCheckSelectorGraph(groups, policies); err != nil {
		return nil, err
	}
	providerConfig, err := projectTunBoundProviders(root["rule-providers"], resources)
	if err != nil {
		return nil, err
	}
	rules, err := projectTunBoundRules(root["rules"], policies, providerConfig)
	if err != nil {
		return nil, err
	}

	dns, err := projectTunDNS(root["dns"], policies, providerConfig)
	if err != nil {
		return nil, err
	}
	hosts, err := projectTunHosts(root["hosts"])
	if err != nil {
		return nil, err
	}
	// Pinned Mihomo's config.parseTun derives the interface prefix from
	// dns.fake-ip-range and replaces the length with /30. RawTun intentionally
	// has no inet4-address YAML field. sing_tun inserts the next address as
	// its internal DNS endpoint, so the owned pair is 198.18.0.1/198.18.0.2.
	// Let auto-route install the upstream IPv4 routes and detect the real
	// outbound interface. Strict routing/WFP and IPv6 are not enabled; this is
	// not a kill switch and does not claim to capture Windows IPv6 traffic.
	// Domain rules need fake-IP mapping. Retain the subscription's validated
	// resolvers/policies/filters, never replace them with an unrelated default;
	// only absent DNS uses the core's explicit IPv4 bootstrap/DoH/DoT defaults.
	config := map[string]any{
		"mode": "rule", "log-level": "info", "ipv6": false, "allow-lan": false,
		"geo-auto-update": false, "find-process-mode": processMode,
		"profile": map[string]bool{"store-selected": false, "store-fake-ip": false},
		"tun": map[string]any{
			"enable": true, "device": adapter, "stack": "mixed",
			"auto-route": true, "auto-detect-interface": true,
			"strict-route": false, "dns-hijack": []string{"any:53"},
		},
		"dns":     dns,
		"proxies": proxies, "proxy-groups": groups, "rules": rules,
	}
	for _, key := range []string{"tcp-concurrent", "unified-delay"} {
		if n := root[key]; n != nil {
			value, ok := tunReadBool(n)
			if !ok {
				return nil, fmt.Errorf("TUN %s 必须为 YAML 布尔值", key)
			}
			config[key] = value
		}
	}
	if len(providerConfig) != 0 {
		config["rule-providers"] = providerConfig
	}
	if len(hosts) != 0 {
		config["hosts"] = hosts
	}
	out, err := yaml.Marshal(config)
	if err != nil {
		return nil, errors.New("无法生成 TUN 配置")
	}
	return out, nil
}

// No YAML node is ever decoded to a destination Go string/bool/int (yaml.v3
// may coerce types). Aliases, merge keys, and custom tags are not dereferenced.
func tunReadMapping(n *yaml.Node, label string, allowed []string) (map[string]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode || n.ShortTag() != "!!map" {
		return nil, fmt.Errorf("%s：必须为 YAML 映射", label)
	}
	out := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		key, ok := tunReadString(n.Content[i], 128)
		if !ok || key == "<<" || out[key] != nil {
			return nil, fmt.Errorf("%s：映射的键必须是唯一字符串，不支持 YAML 合并键", label)
		}
		if allowed != nil && !tunStringIn(key, allowed) {
			return nil, fmt.Errorf("%s：包含 TUN 不支持的字段（仅支持基础内联配置）", label)
		}
		out[key] = n.Content[i+1]
	}
	return out, nil
}

func tunReadSequence(n *yaml.Node, label string, max int) ([]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.SequenceNode || n.ShortTag() != "!!seq" || len(n.Content) > max {
		return nil, fmt.Errorf("%s：必须为 YAML 列表且最多 %d 项", label, max)
	}
	return n.Content, nil
}

func tunReadString(n *yaml.Node, max int) (string, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" || len(n.Value) == 0 || len(n.Value) > max || !utf8.ValidString(n.Value) {
		return "", false
	}
	for _, r := range n.Value {
		if !unicode.IsPrint(r) {
			return "", false
		}
	}
	return n.Value, true
}

func tunStringIn(value string, allowed []string) bool {
	for _, item := range allowed {
		if value == item {
			return true
		}
	}
	return false
}

func tunNewPolicyName(n *yaml.Node, label string) (string, error) {
	name, ok := tunReadString(n, 128)
	if !ok || strings.TrimSpace(name) != name || strings.Contains(name, ",") ||
		tunStringIn(strings.ToUpper(name), []string{"DIRECT", "REJECT", "REJECT-DROP", "COMPATIBLE", "PASS", "PASS-RULE", "GLOBAL"}) {
		return "", fmt.Errorf("%s：名称无效或与内置策略冲突", label)
	}
	return name, nil
}

func tunDNSName(value string) bool {
	if len(value) == 0 || len(value) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(value, "."), ".") {
		if !tunDNSLabelPattern.MatchString(label) {
			return false
		}
	}
	return true
}

func tunIPv4Host(value string) bool {
	if ip, err := netip.ParseAddr(value); err == nil {
		return ip.Is4() && ip.IsGlobalUnicast()
	}
	// Invalid numeric addresses must not fall through as DNS names.
	return strings.ContainsAny(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") && tunDNSName(value)
}

func tunPort(value string) (int, bool) {
	if !tunDecimalPattern.MatchString(value) {
		return 0, false
	}
	port, err := strconv.Atoi(value)
	return port, err == nil && port <= 65535
}

func tunReadBool(n *yaml.Node) (bool, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" {
		return false, false
	}
	switch strings.ToLower(n.Value) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func tunProjectProxy(n *yaml.Node, label string) (map[string]any, error) {
	m, err := tunReadMapping(n, label, nil)
	if err != nil {
		return nil, err
	}
	kind, ok := tunReadString(m["type"], 16)
	if !ok || (kind != "ss" && kind != "trojan" && kind != "vless") {
		return nil, fmt.Errorf("%s：TUN 仅支持基础内联 Shadowsocks (ss)、Trojan 和 VLESS 节点", label)
	}
	if kind == "vless" {
		return tunProjectVLESS(m, label)
	}
	allowed := []string{"name", "type", "server", "port", "password", "udp", "tfo"}
	if kind == "ss" {
		allowed = append(allowed, "cipher")
	} else {
		allowed = append(allowed, "network", "sni", "alpn", "skip-cert-verify")
	}
	for key := range m {
		if !tunStringIn(key, allowed) {
			return nil, fmt.Errorf("%s：包含 TUN 不支持的节点字段（不支持插件、外部文件或附加传输选项）", label)
		}
	}
	name, err := tunNewPolicyName(m["name"], label)
	if err != nil {
		return nil, err
	}
	server, ok := tunReadString(m["server"], 253)
	if !ok || !tunProjectionHost(server) {
		return nil, fmt.Errorf("%s：server 必须为 DNS 主机名或可用的 IPv4 地址或 IPv6 地址", label)
	}
	var port int
	if v := m["port"]; v != nil && v.Kind == yaml.ScalarNode && v.ShortTag() == "!!int" {
		port, _ = tunPort(v.Value)
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("%s：port 必须为 1 到 65535 的十进制整数", label)
	}
	password, ok := tunReadString(m["password"], 1024)
	if !ok {
		return nil, fmt.Errorf("%s：password 必须为非空的 YAML 字符串", label)
	}
	out := map[string]any{"name": name, "type": kind, "server": server, "port": port, "password": password}
	for _, field := range []string{"udp", "tfo"} {
		if v := m[field]; v != nil {
			b, ok := tunReadBool(v)
			if !ok {
				return nil, fmt.Errorf("%s：%s 必须为 YAML 布尔值", label, field)
			}
			out[field] = b
		}
	}
	if kind == "ss" {
		return tunProjectSS(m, out, password, label)
	}
	return tunProjectTrojan(m, out, label)
}

func tunProjectSS(m map[string]*yaml.Node, out map[string]any, password, label string) (map[string]any, error) {
	cipher, _ := tunReadString(m["cipher"], 64)
	var keyBytes int
	switch cipher {
	case "aes-128-gcm", "aes-192-gcm", "aes-256-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305":
	case "2022-blake3-aes-128-gcm":
		keyBytes = 16
	case "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305":
		keyBytes = 32
	default:
		return nil, fmt.Errorf("%s：TUN 仅支持 Shadowsocks AEAD 或 2022 加密方法", label)
	}
	if keyBytes != 0 {
		keys := strings.Split(password, ":")
		if cipher == "2022-blake3-chacha20-poly1305" && len(keys) != 1 {
			return nil, fmt.Errorf("%s：此 Shadowsocks 2022 加密方法仅支持单一密钥", label)
		}
		for _, text := range keys {
			key, err := base64.StdEncoding.Strict().DecodeString(text)
			if err != nil || len(key) != keyBytes {
				return nil, fmt.Errorf("%s：Shadowsocks 2022 密钥的 Base64 格式或长度无效", label)
			}
		}
	}
	out["cipher"] = cipher
	return out, nil
}

func tunProjectTrojan(m map[string]*yaml.Node, out map[string]any, label string) (map[string]any, error) {
	if v := m["network"]; v != nil {
		if network, ok := tunReadString(v, 16); !ok || network != "tcp" {
			return nil, fmt.Errorf("%s：TUN 仅支持 Trojan TCP 传输", label)
		}
	}
	out["skip-cert-verify"] = false
	if v := m["skip-cert-verify"]; v != nil {
		skip, ok := tunReadBool(v)
		if !ok {
			return nil, fmt.Errorf("%s：Trojan TLS 证书验证选项必须为 YAML 布尔值", label)
		}
		out["skip-cert-verify"] = skip
	}
	if v := m["sni"]; v != nil {
		sni, ok := tunReadString(v, 253)
		if !ok || !tunDNSName(sni) {
			return nil, fmt.Errorf("%s：Trojan sni 必须为 DNS 主机名", label)
		}
		out["sni"] = sni
	}
	if v := m["alpn"]; v != nil {
		list, err := tunReadSequence(v, label+" ALPN", 2)
		if err != nil {
			return nil, err
		}
		var alpn []string
		for _, element := range list {
			value, ok := tunReadString(element, 8)
			if !ok || (value != "h2" && value != "http/1.1") || tunStringIn(value, alpn) {
				return nil, fmt.Errorf("%s：Trojan ALPN 仅支持不重复的 h2、http/1.1", label)
			}
			alpn = append(alpn, value)
		}
		if len(alpn) != 0 {
			out["alpn"] = alpn
		}
	}
	return out, nil
}

func tunProjectSelector(n *yaml.Node, label string) (map[string]any, error) {
	return tunProjectGroup(n, label)
}

func tunCheckSelectorGraph(groups []map[string]any, policies map[string]bool) error {
	members := make(map[string][]string, len(groups))
	for i, group := range groups {
		list, _ := group["proxies"].([]string)
		for _, member := range list {
			// The pinned core installs these builtins before resolving groups.
			if !policies[member] && !tunStringIn(member, []string{"COMPATIBLE", "PASS", "PASS-RULE"}) {
				return fmt.Errorf("TUN 策略组第 %d 项：引用了未知节点或策略", i+1)
			}
		}
		members[group["name"].(string)] = list
	}
	height := make(map[string]int, len(groups))
	visiting := make(map[string]bool, len(groups))
	var visit func(string) int
	visit = func(name string) int {
		if visiting[name] {
			return tunMaxSelectDepth + 1
		}
		if old := height[name]; old != 0 {
			return old
		}
		if members[name] == nil {
			return 0
		}
		visiting[name] = true
		h := 1
		for _, child := range members[name] {
			h = max(h, visit(child)+1)
			if h > tunMaxSelectDepth {
				break
			}
		}
		height[name] = h
		delete(visiting, name)
		return h
	}
	for i, group := range groups {
		if visit(group["name"].(string)) > tunMaxSelectDepth {
			return fmt.Errorf("TUN 策略组第 %d 项：select 存在循环引用或嵌套过深", i+1)
		}
	}
	return nil
}

func tunProjectRules(n *yaml.Node, policies map[string]bool) ([]string, error) {
	list, err := tunReadSequence(n, "TUN 规则", tunMaxRules)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for i, node := range list {
		label := fmt.Sprintf("TUN 规则第 %d 项", i+1)
		value, ok := tunReadString(node, 1024)
		if !ok {
			return nil, fmt.Errorf("%s：必须为非空 YAML 字符串", label)
		}
		parts := strings.Split(value, ",")
		for j := range parts {
			parts[j] = strings.TrimSpace(parts[j])
		}
		kind := parts[0]
		if kind == "MATCH" {
			if len(parts) != 2 || i != len(list)-1 || !policies[parts[1]] {
				return nil, fmt.Errorf("%s：MATCH 只能位于末尾且必须指向已知策略", label)
			}
			out = append(out, strings.Join(parts, ","))
			continue
		}
		if !tunStringIn(kind, []string{"DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD", "IP-CIDR", "IP-CIDR6", "PROCESS-NAME", "DST-PORT", "SRC-PORT", "NETWORK"}) {
			if tunRuleKindPattern.MatchString(kind) {
				return nil, fmt.Errorf("%s：TUN 不支持此规则类型（%s）", label, kind)
			}
			return nil, fmt.Errorf("%s：TUN 不支持此规则类型", label)
		}
		allowNoResolve := kind == "IP-CIDR" || kind == "IP-CIDR6"
		if len(parts) < 3 || len(parts) > 4 || (len(parts) == 4 && (!allowNoResolve || parts[3] != "no-resolve")) {
			return nil, fmt.Errorf("%s：规则参数无效", label)
		}
		if !policies[parts[2]] {
			return nil, fmt.Errorf("%s：目标不是已知节点或策略", label)
		}
		var valid bool
		errDetail := "域名或 IPv4 CIDR 无效"
		switch kind {
		case "DOMAIN", "DOMAIN-SUFFIX":
			valid = tunDNSName(parts[1])
		case "DOMAIN-KEYWORD":
			valid = tunDomainKeywordPattern.MatchString(parts[1])
		case "IP-CIDR":
			ip, err := netip.ParsePrefix(parts[1])
			valid = err == nil && ip.Addr().Is4()
			if valid {
				parts[1] = ip.Masked().String()
			}
		case "IP-CIDR6":
			errDetail = "IPv6 CIDR 无效"
			ip, err := netip.ParsePrefix(parts[1])
			valid = err == nil && ip.Addr().Is6() && ip.Addr().Zone() == ""
			if valid {
				parts[1] = ip.Masked().String()
			}
		case "PROCESS-NAME":
			errDetail = "进程名无效"
			valid = len(parts[1]) <= 255 && processNamePattern.MatchString(parts[1])
		case "DST-PORT", "SRC-PORT":
			errDetail = "端口无效"
			valid = tunNativePort(parts[1])
		case "NETWORK":
			errDetail = "网络协议无效（仅支持 tcp 或 udp）"
			lower := strings.ToLower(parts[1])
			valid = lower == "tcp" || lower == "udp"
			if valid {
				parts[1] = lower
			}
		}
		if !valid {
			return nil, fmt.Errorf("%s：%s", label, errDetail)
		}
		out = append(out, strings.Join(parts, ","))
	}
	if len(out) == 0 || !strings.HasPrefix(out[len(out)-1], "MATCH,") {
		return nil, errors.New("TUN 规则必须以显式 MATCH 兜底策略结束")
	}
	return out, nil
}
