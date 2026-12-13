package main

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	tunDNSMaxEndpoints  = 64
	tunDNSMaxMapping    = 256
	tunDNSMaxFilter     = 4096
	tunDNSMaxString     = 4096
	tunDefaultFakeIPTTL = 1
)

func defaultTunFakeIPFilter() []string {
	return []string{
		"*.lan",
		"*.local",
		"dns.msftncsi.com",
		"www.msftncsi.com",
		"www.msftconnecttest.com",
		"ipv6.msftconnecttest.com",
		"time.*.com",
		"time.*.gov",
		"time.*.edu.cn",
		"time.*.apple.com",
		"ntp.*.com",
		"*.ntp.org.cn",
		"+.pool.ntp.org",
	}
}

// Pinned Mihomo config.RawDNS uses an ordered map. In particular a rule-set
// policy separates runs of native trie policies, so sorting its keys changes
// matching priority. This value owns only validated strings, not source nodes.
type tunDNSPolicyEntry struct {
	key     string
	servers []string
	scalar  bool
}

type tunDNSPolicy []tunDNSPolicyEntry

func (p tunDNSPolicy) MarshalYAML() (any, error) {
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, entry := range p {
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: entry.key}
		value := &yaml.Node{}
		var v any = entry.servers
		if entry.scalar {
			v = entry.servers[0]
		}
		if err := value.Encode(v); err != nil {
			return nil, err
		}
		out.Content = append(out.Content, key, value)
	}
	return out, nil
}

// projectTunDNS retains the native, side-effect-bounded DNS configuration. The
// caller supplies ONLY verified proxy/group identities and bound file-provider
// snapshots. Socket ownership and the fake-IP topology always belong to TUN.
// OS hosts reads are not allowed; use-hosts still defaults to the core's true
// and refers to the separately projected in-memory root hosts configuration.
func projectTunDNS(n *yaml.Node, policies map[string]bool, providers map[string]any) (map[string]any, error) {
	out := map[string]any{
		"enable": true, "ipv6": false, "enhanced-mode": "fake-ip", "fake-ip-range": "198.18.0.1/16",
		"fake-ip-ttl":        tunDefaultFakeIPTTL,
		"use-system-hosts":   false,
		"default-nameserver": []string{"223.5.5.5", "1.0.0.1"},
		"nameserver":         []string{"https://doh.pub/dns-query", "tls://223.5.5.5:853"},
	}
	if n == nil {
		out["fake-ip-filter"] = defaultTunFakeIPFilter()
		return out, nil
	}
	if err := tunDNSValidateTree(n); err != nil {
		return nil, err
	}
	allowed := []string{
		"enable", "ipv6", "enhanced-mode", "fake-ip-range", "fake-ip-range6", "listen", "listen-routing-mark",
		"prefer-h3", "ipv6-timeout", "use-hosts", "use-system-hosts", "respect-rules",
		"nameserver", "default-nameserver", "direct-nameserver", "proxy-server-nameserver", "fallback",
		"nameserver-policy", "proxy-server-nameserver-policy", "direct-nameserver-follow-policy",
		"fake-ip-filter", "fake-ip-filter-mode", "fake-ip-ttl", "fallback-filter", "fallback-lazy-query",
		"cache-algorithm", "cache-max-size",
	}
	m, err := tunReadMapping(n, "TUN DNS", allowed)
	if err != nil {
		// Do not include unknown source keys or their values in diagnostics.
		return nil, fmt.Errorf("TUN DNS：包含不支持的字段或不是有效映射")
	}
	for _, field := range []string{"enable", "ipv6", "prefer-h3", "use-hosts", "use-system-hosts", "respect-rules", "direct-nameserver-follow-policy", "fallback-lazy-query"} {
		if value := m[field]; value != nil {
			b, ok := tunReadBool(value)
			if !ok {
				return nil, fmt.Errorf("TUN DNS：%s 必须为 YAML 布尔值", field)
			}
			if field == "use-system-hosts" && b {
				return nil, fmt.Errorf("TUN DNS：use-system-hosts=true 会读取系统 hosts，未获授权")
			}
			if field != "enable" && field != "ipv6" {
				out[field] = b
			}
		}
	}
	// Validate even deliberately discarded topology/socket fields. A malformed
	// nested alias or custom tag cannot hide under a discarded field.
	for _, field := range []string{"enhanced-mode", "fake-ip-range", "fake-ip-range6", "listen"} {
		if value := m[field]; value != nil {
			text, ok := tunProjectionString(value, tunDNSMaxString, true)
			if !ok {
				return nil, fmt.Errorf("TUN DNS：固定拓扑或监听字段类型无效")
			}
			switch field {
			case "enhanced-mode":
				if !tunStringIn(strings.ToLower(text), []string{"normal", "redir-host", "fake-ip"}) {
					return nil, fmt.Errorf("TUN DNS：enhanced-mode 无效")
				}
			case "fake-ip-range", "fake-ip-range6":
				if text != "" {
					prefix, e := netip.ParsePrefix(text)
					if e != nil || prefix.Addr().Zone() != "" || (field == "fake-ip-range" && !prefix.Addr().Is4()) || (field == "fake-ip-range6" && !prefix.Addr().Is6()) {
						return nil, fmt.Errorf("TUN DNS：固定 fake-IP 范围类型无效")
					}
				}
			}
		}
	}
	for _, spec := range []struct {
		field string
		max   int
	}{
		{"ipv6-timeout", 60000}, {"fake-ip-ttl", 86400}, {"cache-max-size", 65536}, {"listen-routing-mark", 2147483647},
	} {
		if value := m[spec.field]; value != nil {
			i, ok := tunProjectionInt(value, 0, spec.max)
			if !ok {
				return nil, fmt.Errorf("TUN DNS：%s 必须为有界非负十进制整数", spec.field)
			}
			if spec.field != "listen-routing-mark" {
				out[spec.field] = i
			}
		}
	}
	if value := m["cache-algorithm"]; value != nil {
		text, ok := tunProjectionString(value, 16, true)
		if !ok || !tunStringIn(text, []string{"", "lru", "arc"}) {
			return nil, fmt.Errorf("TUN DNS：cache-algorithm 不受支持")
		}
		out["cache-algorithm"] = text
	}
	for _, field := range []string{"nameserver", "default-nameserver", "direct-nameserver", "proxy-server-nameserver", "fallback"} {
		if value := m[field]; value != nil {
			servers, err := tunDNSProjectEndpoints(value, field, policies, field == "default-nameserver", false)
			if err != nil {
				return nil, err
			}
			if (field == "nameserver" || field == "default-nameserver") && len(servers) == 0 {
				return nil, fmt.Errorf("TUN DNS：%s 不得为空", field)
			}
			out[field] = servers
		}
	}
	proxyServers, _ := out["proxy-server-nameserver"].([]string)
	if respect, _ := out["respect-rules"].(bool); respect && len(proxyServers) == 0 {
		return nil, fmt.Errorf("TUN DNS：respect-rules 需要非空 proxy-server-nameserver")
	}
	for _, field := range []string{"nameserver-policy", "proxy-server-nameserver-policy"} {
		if value := m[field]; value != nil {
			policy, err := tunDNSProjectPolicy(value, field, policies, providers)
			if err != nil {
				return nil, err
			}
			if field == "proxy-server-nameserver-policy" && len(policy) != 0 && len(proxyServers) == 0 {
				return nil, fmt.Errorf("TUN DNS：proxy-server-nameserver-policy 需要非空 proxy-server-nameserver")
			}
			out[field] = policy
		}
	}
	filterMode := "blacklist"
	if value := m["fake-ip-filter-mode"]; value != nil {
		text, ok := tunReadString(value, 16)
		if !ok || !tunStringIn(strings.ToLower(text), []string{"blacklist", "whitelist", "rule"}) {
			return nil, fmt.Errorf("TUN DNS：fake-ip-filter-mode 不受支持")
		}
		filterMode = strings.ToLower(text)
		out["fake-ip-filter-mode"] = text
	}
	if value := m["fake-ip-filter"]; value != nil {
		list, err := tunReadSequence(value, "TUN DNS fake-ip-filter", tunDNSMaxFilter)
		if err != nil {
			return nil, err
		}
		filters := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := tunReadString(item, tunDNSMaxString)
			if !ok || (filterMode != "rule" && !tunDNSDomainReference(text, providers, false)) || (filterMode == "rule" && !tunDNSFilterRule(text, providers)) {
				return nil, fmt.Errorf("TUN DNS：fake-ip-filter 含无效域名、未绑定资源或不支持的规则（GEO 未授权）")
			}
			filters = append(filters, text)
		}
		out["fake-ip-filter"] = filters
	} else if filterMode == "rule" {
		// The upstream's default filters are native domains, not rule syntax.
		return nil, fmt.Errorf("TUN DNS：rule 模式需要显式 fake-ip-filter")
	} else if filterMode == "blacklist" {
		// Avoid handing fake IPs to local/NCSI/NTP names when the profile does
		// not specify its own blacklist filter.
		out["fake-ip-filter"] = defaultTunFakeIPFilter()
	}
	if value := m["fallback-filter"]; value != nil {
		filter, err := tunDNSProjectFallbackFilter(value)
		if err != nil {
			return nil, err
		}
		out["fallback-filter"] = filter
	}
	if fallback, _ := out["fallback"].([]string); len(fallback) != 0 {
		filter, _ := out["fallback-filter"].(map[string]any)
		geoIP, explicit := filter["geoip"].(bool)
		// Pinned RawDNS defaults geoip=true: do not silently replace an
		// implicit behavior-affecting Geo filter or cause a resource download.
		if !explicit || geoIP {
			return nil, fmt.Errorf("TUN DNS：fallback 默认启用 GEO，需显式 fallback-filter.geoip=false 或已核验的 Geo 方案")
		}
	}
	return out, nil
}

// Validate the entire consumed tree before accessing individual fields. Limits
// also cover ignored fields, mapping keys, and adversarial hand-made yaml.Nodes.
func tunDNSValidateTree(n *yaml.Node) error {
	budget := 131072
	var walk func(*yaml.Node, int) bool
	walk = func(n *yaml.Node, depth int) bool {
		budget--
		if n == nil || budget < 0 || depth > 16 || n.Alias != nil || n.Anchor != "" || len(n.Value) > tunDNSMaxString || !utf8.ValidString(n.Value) {
			return false
		}
		switch n.Kind {
		case yaml.MappingNode:
			if n.ShortTag() != "!!map" || len(n.Content)%2 != 0 || len(n.Content)/2 > tunDNSMaxMapping {
				return false
			}
			seen := make(map[string]bool, len(n.Content)/2)
			for i := 0; i < len(n.Content); i += 2 {
				key := n.Content[i]
				text, ok := tunReadString(key, tunDNSMaxString)
				if !ok || text == "<<" || seen[text] || !walk(key, depth+1) || !walk(n.Content[i+1], depth+1) {
					return false
				}
				seen[text] = true
			}
		case yaml.SequenceNode:
			if n.ShortTag() != "!!seq" || len(n.Content) > tunDNSMaxFilter {
				return false
			}
			for _, item := range n.Content {
				if !walk(item, depth+1) {
					return false
				}
			}
		case yaml.ScalarNode:
			if len(n.Content) != 0 || !tunStringIn(n.ShortTag(), []string{"!!str", "!!bool", "!!int", "!!null"}) {
				return false
			}
			for _, r := range n.Value {
				if !unicode.IsPrint(r) {
					return false
				}
			}
		default:
			return false
		}
		return true
	}
	if !walk(n, 0) {
		return fmt.Errorf("TUN DNS/hosts：YAML 类型、唯一键、别名、标签或大小边界无效")
	}
	return nil
}

func tunDNSProjectEndpoints(n *yaml.Node, field string, policies map[string]bool, bootstrap, scalarAllowed bool) ([]string, error) {
	var list []*yaml.Node
	if scalarAllowed && n.Kind == yaml.ScalarNode {
		list = []*yaml.Node{n}
	} else {
		var err error
		list, err = tunReadSequence(n, "TUN DNS "+field, tunDNSMaxEndpoints)
		if err != nil {
			return nil, err
		}
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := tunReadString(item, tunDNSMaxString)
		if !ok || !tunDNSSafeEndpoint(text, policies, bootstrap) {
			return nil, fmt.Errorf("TUN DNS：%s 含不安全或不支持的解析器端点（不回显源值）", field)
		}
		out = append(out, text)
	}
	return out, nil
}

// This mirrors parsePureDNSServer/parseNameServer at the pinned source revision,
// but limits transports and refuses the core's interface fallback. Fragment
// parsing MUST use url.Parse's decoded Fragment, not split the raw URL string.
func tunDNSSafeEndpoint(text string, policies map[string]bool, bootstrap bool) bool {
	if text == "" || strings.TrimSpace(text) != text || strings.ContainsAny(text, "\\\r\n\t") {
		return false
	}
	pure := text
	if !strings.Contains(pure, "://") {
		if ip, err := netip.ParseAddr(pure); err == nil && ip.Is6() {
			pure = "[" + pure + "]"
		}
		pure = "udp://" + pure
	}
	u, err := url.Parse(pure)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.RawQuery != "" || u.ForceQuery {
		return false
	}
	if !tunStringIn(u.Scheme, []string{"udp", "tcp", "tls", "https"}) {
		return false
	}
	host := u.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	if ipErr == nil {
		if !tunDNSSafeIP(ip) {
			return false
		}
	} else if bootstrap || !tunDNSSafeRemoteHost(host) {
		return false
	}
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		for _, r := range port {
			if r < '0' || r > '9' {
				return false
			}
		}
		i, err := strconv.Atoi(port)
		if err != nil || i < 1 || i > 65535 {
			return false
		}
	}
	if u.Scheme == "https" {
		// Pinned clearURL discards RawQuery and RawPath. No nonempty query
		// can retain request semantics, and encoded separators/traversal must
		// not be silently rewritten. Ordinary request paths survive exactly.
		canonical := (&url.URL{Path: u.Path}).EscapedPath()
		if u.EscapedPath() != canonical || strings.ContainsAny(u.Path, "\\\r\n\t") {
			return false
		}
		for _, r := range u.Path {
			if !unicode.IsPrint(r) {
				return false
			}
		}
	} else if u.Path != "" || u.RawPath != "" {
		return false
	}
	if u.Fragment == "" {
		return !strings.Contains(text, "#")
	}
	seen := map[string]bool{}
	proxySeen := false
	for _, token := range strings.Split(u.Fragment, "&") {
		if token == "" {
			return false
		}
		parts := strings.SplitN(token, "=", 2)
		if len(parts) == 1 {
			// RULES is a special routing instruction, not a proxy identity.
			if proxySeen || token == "RULES" || !policies[token] {
				return false
			}
			proxySeen = true
			continue
		}
		key, value := parts[0], parts[1]
		if seen[key] {
			return false
		}
		seen[key] = true
		switch key {
		case "h3":
			if u.Scheme != "https" || (value != "true" && value != "false") {
				return false
			}
		case "skip-cert-verify":
			if (u.Scheme != "https" && u.Scheme != "tls") || value != "false" {
				return false
			}
		case "name-cert-verify":
			if (u.Scheme != "https" && u.Scheme != "tls") || !tunDNSSafeRemoteHost(value) {
				return false
			}
		case "disable-reuse":
			if u.Scheme != "tls" || (value != "true" && value != "false") {
				return false
			}
		case "disable-ipv4", "disable-ipv6", "ecs-override":
			if value != "true" && value != "false" {
				return false
			}
		case "ecs":
			if prefix, err := netip.ParsePrefix(value); err == nil {
				if prefix.Addr().Zone() != "" || prefix.Addr().Is4In6() {
					return false
				}
			} else if ip, err := netip.ParseAddr(value); err != nil || ip.Zone() != "" || ip.Is4In6() {
				return false
			}
		default:
			if !strings.HasPrefix(key, "disable-qtype-") || (value != "true" && value != "false") {
				return false
			}
			// Unknown DNS RR types are silently ignored by the fixed core.
			qtype, err := strconv.Atoi(strings.TrimPrefix(key, "disable-qtype-"))
			if err != nil || !tunDNSKnownQType(qtype) || key != "disable-qtype-"+strconv.Itoa(qtype) {
				return false
			}
		}
	}
	return true
}

func tunDNSKnownQType(qtype int) bool {
	switch qtype {
	case 1, 2, 5, 6, 12, 15, 16, 28, 33, 35, 39, 43, 44, 46, 47, 48, 50, 64, 65, 99, 108, 109, 249, 250, 251, 252, 255, 256, 257:
		return true
	default:
		return false
	}
}

func tunDNSSafeIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsValid() && ip.Zone() == "" && ip.IsGlobalUnicast() && !ip.IsLoopback() &&
		!ip.IsLinkLocalUnicast() && !(ip.Is4() && (ip.As4()[0] == 0 || netip.MustParsePrefix("198.18.0.0/16").Contains(ip)))
}

func tunDNSSafeRemoteHost(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	letter := false
	for _, r := range lower {
		if r >= 'a' && r <= 'z' {
			letter = true
		}
	}
	return letter && tunDNSName(host) && strings.Contains(lower, ".") && lower != "localhost.localdomain" &&
		!strings.HasSuffix(lower, ".localhost") && !strings.HasSuffix(lower, ".local") && !strings.HasSuffix(lower, ".localdomain")
}

func tunDNSProjectPolicy(n *yaml.Node, field string, policies map[string]bool, providers map[string]any) (tunDNSPolicy, error) {
	if n.Kind != yaml.MappingNode || n.ShortTag() != "!!map" || len(n.Content)/2 > tunDNSMaxMapping {
		return nil, fmt.Errorf("TUN DNS：%s 必须为有界映射", field)
	}
	out := make(tunDNSPolicy, 0, len(n.Content)/2)
	for i := 0; i < len(n.Content); i += 2 {
		key, ok := tunReadString(n.Content[i], tunDNSMaxString)
		if !ok || !tunDNSDomainReference(key, providers, true) {
			return nil, fmt.Errorf("TUN DNS：%s 含无效域名或未绑定规则资源（GEO 未授权）", field)
		}
		value := n.Content[i+1]
		servers, err := tunDNSProjectEndpoints(value, field, policies, false, true)
		if err != nil {
			return nil, err
		}
		if len(servers) == 0 {
			return nil, fmt.Errorf("TUN DNS：%s 的解析器不得为空", field)
		}
		out = append(out, tunDNSPolicyEntry{key: key, servers: servers, scalar: value.Kind == yaml.ScalarNode})
	}
	return out, nil
}

func tunDNSDomainReference(text string, providers map[string]any, commaDomains bool) bool {
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "rule-set:") {
		names := text[len("rule-set:"):]
		if strings.Contains(names, ":") {
			return false
		}
		for _, name := range strings.Split(names, ",") {
			if !tunDNSBoundDomainProvider(name, providers) {
				return false
			}
		}
		return true
	}
	if strings.ContainsAny(text, ":/\\") {
		return false
	}
	if commaDomains {
		for _, domain := range strings.Split(text, ",") {
			if !tunDNSDomainPattern(domain) {
				return false
			}
		}
		return true
	}
	return tunDNSDomainPattern(text)
}

func tunDNSBoundDomainProvider(name string, providers map[string]any) bool {
	if name == "" || len(name) > 128 || strings.TrimSpace(name) != name || strings.ContainsAny(name, ":,") {
		return false
	}
	p, ok := providers[name].(map[string]any)
	if !ok || len(p) != 4 || p["type"] != "file" || (p["behavior"] != "domain" && p["behavior"] != "classical") {
		return false
	}
	format, _ := p["format"].(string)
	if !tunStringIn(format, []string{"yaml", "text", "mrs"}) || (format == "mrs" && p["behavior"] == "classical") {
		return false
	}
	id, _ := p["path"].(string)
	if len(id) != 5 || id[0] != 'r' {
		return false
	}
	for _, r := range id[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Safe native trie grammar: exact names, .suffix, +.suffix and whole-label *.
// Keep case, underscore service labels and wildcard position unchanged.
func tunDNSDomainPattern(text string) bool {
	if text == "" || len(text) > 253 || strings.TrimSpace(text) != text || strings.HasSuffix(text, ".") {
		return false
	}
	parts := strings.Split(text, ".")
	for i, part := range parts {
		if part == "" {
			if i != 0 || len(parts) < 2 {
				return false
			}
			continue
		}
		if part == "+" {
			if i != 0 || len(parts) < 2 {
				return false
			}
			continue
		}
		if part == "*" {
			continue
		}
		if len(part) > 63 || strings.HasPrefix(part, "-") || strings.HasSuffix(part, "-") {
			return false
		}
		for _, r := range part {
			if r != '-' && r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

func tunDNSFilterRule(text string, providers map[string]any) bool {
	parts := strings.Split(text, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if len(parts) < 2 || (parts[len(parts)-1] != "fake-ip" && parts[len(parts)-1] != "real-ip") {
		return false
	}
	switch strings.ToUpper(parts[0]) {
	case "MATCH":
		return len(parts) == 2
	case "DOMAIN", "DOMAIN-SUFFIX":
		return len(parts) == 3 && tunDNSName(parts[1])
	case "DOMAIN-KEYWORD":
		return len(parts) == 3 && parts[1] != "" && !strings.ContainsAny(parts[1], ":/\\")
	case "RULE-SET":
		return len(parts) == 3 && tunDNSBoundDomainProvider(parts[1], providers)
	default:
		return false
	}
}

func tunDNSProjectFallbackFilter(n *yaml.Node) (map[string]any, error) {
	m, err := tunReadMapping(n, "TUN DNS fallback-filter", []string{"geoip", "geoip-code", "ipcidr", "domain", "geosite"})
	if err != nil {
		return nil, fmt.Errorf("TUN DNS：fallback-filter 映射无效或含不支持字段")
	}
	out := map[string]any{}
	if value := m["geoip"]; value != nil {
		b, ok := tunReadBool(value)
		if !ok || b {
			return nil, fmt.Errorf("TUN DNS：fallback-filter GEO 未授权，geoip 必须为 false")
		}
		out["geoip"] = b
	}
	if value := m["geoip-code"]; value != nil {
		text, ok := tunReadString(value, 16)
		if !ok {
			return nil, fmt.Errorf("TUN DNS：fallback-filter.geoip-code 类型无效")
		}
		out["geoip-code"] = text
	}
	for _, field := range []string{"ipcidr", "domain", "geosite"} {
		if value := m[field]; value != nil {
			list, err := tunReadSequence(value, "TUN DNS fallback-filter", tunDNSMaxFilter)
			if err != nil {
				return nil, err
			}
			if field == "geosite" && len(list) != 0 {
				return nil, fmt.Errorf("TUN DNS：fallback-filter.geosite 未获 Geo 授权")
			}
			values := make([]string, 0, len(list))
			for _, item := range list {
				text, ok := tunReadString(item, tunDNSMaxString)
				if !ok {
					return nil, fmt.Errorf("TUN DNS：fallback-filter 列表类型无效")
				}
				if field == "ipcidr" {
					prefix, e := netip.ParsePrefix(text)
					if e != nil || prefix.Addr().Zone() != "" || prefix.Addr().Is4In6() {
						return nil, fmt.Errorf("TUN DNS：fallback-filter.ipcidr 无效")
					}
				} else if !tunDNSDomainPattern(text) {
					return nil, fmt.Errorf("TUN DNS：fallback-filter.domain 无效")
				}
				values = append(values, text)
			}
			out[field] = values
		}
	}
	return out, nil
}

// projectTunHosts is the in-memory root hosts subset, never an OS/local-file
// reader. Native IP lists and domain aliases are preserved. The special `lan`
// value is forbidden because parseHosts enumerates interfaces for it.
func projectTunHosts(n *yaml.Node) (map[string]any, error) {
	out := map[string]any{}
	if n == nil {
		return out, nil
	}
	if err := tunDNSValidateTree(n); err != nil {
		return nil, err
	}
	if n.Kind != yaml.MappingNode || n.ShortTag() != "!!map" {
		return nil, fmt.Errorf("TUN hosts：必须为有界映射")
	}
	aliases := map[string]string{}
	canonical := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		key, ok := tunReadString(n.Content[i], 253)
		lower := strings.ToLower(key)
		if !ok || !tunDNSDomainPattern(key) || canonical[lower] {
			return nil, fmt.Errorf("TUN hosts：域名模式无效或规范化后重复")
		}
		canonical[lower] = true
		value := n.Content[i+1]
		var list []*yaml.Node
		if value.Kind == yaml.ScalarNode {
			list = []*yaml.Node{value}
		} else {
			var err error
			list, err = tunReadSequence(value, "TUN hosts", tunDNSMaxEndpoints)
			if err != nil {
				return nil, err
			}
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("TUN hosts：地址列表不得为空")
		}
		values := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := tunReadString(item, tunDNSMaxString)
			if !ok {
				return nil, fmt.Errorf("TUN hosts：值必须为 IP、IP 列表或域名别名")
			}
			if ip, err := netip.ParseAddr(text); err == nil {
				// Unspecified IPs are native in-memory blackhole mappings, not
				// resolver endpoints. Keep them so subscription blocking works.
				blackhole := ip.Zone() == "" && ip.Unmap().IsUnspecified()
				if !blackhole && !tunDNSSafeIP(ip) {
					return nil, fmt.Errorf("TUN hosts：不支持回环、链路本地或 TUN 自有 fake-IP 地址")
				}
			} else {
				target := strings.Trim(text, ".")
				if len(list) != 1 || !tunDNSSafeRemoteHost(target) {
					return nil, fmt.Errorf("TUN hosts：不支持 lan、文件、URL 或混合域名列表")
				}
				aliases[lower] = strings.ToLower(target)
			}
			values = append(values, text)
		}
		if value.Kind == yaml.ScalarNode {
			out[key] = values[0]
		} else {
			out[key] = values
		}
	}
	// A small native trie replica gives alias targets the same exact/wildcard/
	// suffix priority as the fixed core, without reading any files. Detect
	// normalized pattern collisions and cycles BEFORE the core can loop.
	trie := &tunDNSHostTrie{}
	for key := range out {
		parts := strings.Split(strings.ToLower(key), ".")
		if parts[0] == "+" {
			if !trie.insert(parts[1:], strings.ToLower(key)) {
				return nil, fmt.Errorf("TUN hosts：展开后的域名模式冲突")
			}
			parts[0] = ""
		}
		if !trie.insert(parts, strings.ToLower(key)) {
			return nil, fmt.Errorf("TUN hosts：展开后的域名模式冲突")
		}
	}
	for source := range aliases {
		seen := map[string]bool{}
		for current := source; current != ""; {
			if seen[current] {
				return nil, fmt.Errorf("TUN hosts：域名别名构成循环")
			}
			seen[current] = true
			target, ok := aliases[current]
			if !ok {
				break
			}
			current = trie.search(strings.Split(target, "."))
		}
	}
	return out, nil
}

type tunDNSHostTrie struct {
	children map[string]*tunDNSHostTrie
	key      string
}

func (t *tunDNSHostTrie) insert(parts []string, key string) bool {
	for i := len(parts) - 1; i >= 0; i-- {
		if t.children == nil {
			t.children = map[string]*tunDNSHostTrie{}
		}
		if t.children[parts[i]] == nil {
			t.children[parts[i]] = &tunDNSHostTrie{}
		}
		t = t.children[parts[i]]
	}
	if t.key != "" {
		return false
	}
	t.key = key
	return true
}

func (t *tunDNSHostTrie) search(parts []string) string {
	if t == nil {
		return ""
	}
	if len(parts) == 0 {
		return t.key
	}
	if key := t.children[parts[len(parts)-1]].search(parts[:len(parts)-1]); key != "" {
		return key
	}
	if key := t.children["*"].search(parts[:len(parts)-1]); key != "" {
		return key
	}
	if suffix := t.children[""]; suffix != nil {
		return suffix.key
	}
	return ""
}
