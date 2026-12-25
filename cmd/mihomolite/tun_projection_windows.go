package main

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"

	"gopkg.in/yaml.v3"
)

var tunVLESSUUIDPattern = regexp.MustCompile(`\A[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\z`)

// Every field below is explicitly projected. No executable plugins, local
// certificates/keys, transports with external options, or unknown keys survive.
func tunProjectVLESS(m map[string]*yaml.Node, label string) (map[string]any, error) {
	allowed := []string{"name", "type", "server", "port", "uuid", "udp", "tfo", "tls", "network", "servername", "alpn", "flow", "skip-cert-verify", "client-fingerprint", "encryption", "reality-opts", "packet-encoding", "xudp", "packet-addr"}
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
		return nil, fmt.Errorf("%s：server 必须为 DNS 主机名或可用的 IP 地址", label)
	}
	port, ok := tunProjectionInt(m["port"], 1, 65535)
	if !ok {
		return nil, fmt.Errorf("%s：port 必须为 1 到 65535 的十进制整数", label)
	}
	uuid, ok := tunReadString(m["uuid"], 36)
	if !ok || !tunVLESSUUIDPattern.MatchString(uuid) {
		return nil, fmt.Errorf("%s：VLESS uuid 格式无效", label)
	}
	out := map[string]any{"name": name, "type": "vless", "server": server, "port": port, "uuid": uuid}
	for _, field := range []string{"udp", "tfo", "tls", "skip-cert-verify", "xudp", "packet-addr"} {
		if n := m[field]; n != nil {
			b, ok := tunReadBool(n)
			if !ok {
				return nil, fmt.Errorf("%s：%s 必须为 YAML 布尔值", label, field)
			}
			out[field] = b
		}
	}
	for _, field := range []string{"network", "flow", "encryption", "packet-encoding", "client-fingerprint"} {
		if n := m[field]; n != nil {
			text, ok := tunProjectionString(n, 128, true)
			if !ok {
				return nil, fmt.Errorf("%s：VLESS 选项必须为字符串", label)
			}
			var valid bool
			switch field {
			case "network":
				valid = text == "" || text == "tcp"
			case "flow":
				valid = text == "" || text == "xtls-rprx-vision" || text == "xtls-rprx-vision-udp443"
			case "encryption":
				valid = text == "" || text == "none"
			case "packet-encoding":
				valid = text == "" || text == "packetaddr" || text == "xudp"
			case "client-fingerprint":
				valid = tunStringIn(text, []string{"", "chrome", "firefox", "safari", "ios", "android", "edge", "360", "qq", "random", "randomized", "chrome120", "firefox120", "safari16", "chrome_psk", "chrome_psk_shuffle", "chrome_padding_psk_shuffle", "chrome_pq", "chrome_pq_psk"})
			}
			if !valid {
				return nil, fmt.Errorf("%s：VLESS %s 不受支持", label, field)
			}
			out[field] = text
		}
	}
	if n := m["servername"]; n != nil {
		text, ok := tunProjectionString(n, 253, true)
		if !ok || (text != "" && !tunDNSName(text)) {
			return nil, fmt.Errorf("%s：VLESS servername 必须为 DNS 主机名", label)
		}
		out["servername"] = text
	}
	if n := m["alpn"]; n != nil {
		values, err := tunReadSequence(n, label+" ALPN", 16)
		if err != nil {
			return nil, err
		}
		alpn := make([]string, 0, len(values))
		for _, v := range values {
			text, ok := tunReadString(v, 255)
			if !ok {
				return nil, fmt.Errorf("%s：VLESS ALPN 无效", label)
			}
			alpn = append(alpn, text)
		}
		out["alpn"] = alpn
	}
	if n := m["reality-opts"]; n != nil {
		r, err := tunReadMapping(n, label+" Reality", []string{"public-key", "short-id", "support-x25519mlkem768"})
		if err != nil {
			return nil, err
		}
		key, ok := tunReadString(r["public-key"], 43)
		decoded, e := base64.RawURLEncoding.DecodeString(key)
		if !ok || e != nil || len(decoded) != 32 {
			return nil, fmt.Errorf("%s：Reality public-key 无效", label)
		}
		reality := map[string]any{"public-key": key}
		if n := r["short-id"]; n != nil {
			id, ok := tunProjectionString(n, 16, true)
			decoded, e := hex.DecodeString(id)
			if !ok || e != nil || len(decoded) > 8 {
				return nil, fmt.Errorf("%s：Reality short-id 无效", label)
			}
			reality["short-id"] = id
		}
		if n := r["support-x25519mlkem768"]; n != nil {
			b, ok := tunReadBool(n)
			if !ok {
				return nil, fmt.Errorf("%s：Reality 选项必须为布尔值", label)
			}
			reality["support-x25519mlkem768"] = b
		}
		if out["tls"] != true {
			return nil, fmt.Errorf("%s：Reality 必须启用 TLS", label)
		}
		out["reality-opts"] = reality
	}
	if flow, _ := out["flow"].(string); flow != "" && out["tls"] != true {
		return nil, fmt.Errorf("%s：Vision flow 必须启用 TLS", label)
	}
	return out, nil
}

func tunProjectionHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return tunDNSSafeIP(ip)
	}
	return tunDNSSafeRemoteHost(host)
}

func tunSafeGroupURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if portText := u.Port(); portText != "" {
		port, ok := tunPort(portText)
		if !ok || port < 1 || port > 65535 {
			return false
		}
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		unmapped := ip.Unmap()
		return tunDNSSafeIP(unmapped) && !unmapped.IsPrivate()
	}
	return tunDNSSafeRemoteHost(host)
}

func tunProjectionString(n *yaml.Node, max int, empty bool) (string, bool) {
	if empty && n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str" && n.Value == "" {
		return "", true
	}
	return tunReadString(n, max)
}

func tunProjectionInt(n *yaml.Node, minValue, maxValue int) (int, bool) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" || n.Value == "" {
		return 0, false
	}
	for _, r := range n.Value {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	v, e := strconv.Atoi(n.Value)
	return v, e == nil && v >= minValue && v <= maxValue
}

// Matches pinned outboundgroup/parser.go: include-all expands BOTH categories;
// preserve the switch for the core (including sorted node order, filters, and
// COMPATIBLE empty fallback), never rewrite it as include-all-proxies.
func tunProjectGroup(n *yaml.Node, label string) (map[string]any, error) {
	m, err := tunReadMapping(n, label, []string{"name", "type", "proxies", "icon", "hidden", "include-all", "include-all-proxies", "include-all-providers", "filter", "exclude-filter", "url", "interval", "lazy", "tolerance", "timeout", "max-failed-times", "disable-udp", "strategy"})
	if err != nil {
		return nil, err
	}
	name, err := tunNewPolicyName(m["name"], label)
	if err != nil {
		return nil, err
	}
	kind, ok := tunReadString(m["type"], 16)
	if !ok || !tunStringIn(kind, []string{"select", "url-test", "fallback", "load-balance"}) {
		return nil, fmt.Errorf("%s：TUN 仅支持 select/url-test/fallback/load-balance 策略组", label)
	}
	out := map[string]any{"name": name, "type": kind}
	for _, field := range []string{"hidden", "include-all", "include-all-proxies", "include-all-providers", "lazy", "disable-udp"} {
		if n := m[field]; n != nil {
			b, ok := tunReadBool(n)
			if !ok {
				return nil, fmt.Errorf("%s：%s 必须为 YAML 布尔值", label, field)
			}
			out[field] = b
		}
	}
	for _, field := range []string{"icon", "filter", "exclude-filter", "url", "strategy"} {
		if n := m[field]; n != nil {
			text, ok := tunProjectionString(n, 4096, true)
			if !ok {
				return nil, fmt.Errorf("%s：策略组选项必须为字符串", label)
			}
			switch field {
			case "filter", "exclude-filter":
				if err := validateTunGroupRegex(text); err != nil {
					return nil, fmt.Errorf("%s：策略组筛选正则不符合有界有限语法", label)
				}
			case "url":
				if text != "" {
					if !tunSafeGroupURL(text) {
						return nil, fmt.Errorf("%s：策略组测速 URL 无效", label)
					}
				}
			case "strategy":
				if kind != "load-balance" || !tunStringIn(text, []string{"", "consistent-hashing", "round-robin", "sticky-sessions"}) {
					return nil, fmt.Errorf("%s：策略组 strategy 无效", label)
				}
			}
			out[field] = text
		}
	}
	for _, field := range []string{"interval", "timeout", "max-failed-times", "tolerance"} {
		if n := m[field]; n != nil {
			bound := int(^uint32(0) >> 1)
			if field == "tolerance" {
				bound = 65535
				if kind != "url-test" {
					return nil, fmt.Errorf("%s：tolerance 仅用于 url-test", label)
				}
			}
			v, ok := tunProjectionInt(n, 0, bound)
			if !ok {
				return nil, fmt.Errorf("%s：策略组数值选项无效", label)
			}
			out[field] = v
		}
	}
	members := []string{}
	if n := m["proxies"]; n != nil {
		values, err := tunReadSequence(n, label+"的成员", tunMaxProxies+tunMaxGroups+4)
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, v := range values {
			member, ok := tunReadString(v, 128)
			if !ok || seen[member] {
				return nil, fmt.Errorf("%s：策略组成员必须为不重复的字符串", label)
			}
			seen[member] = true
			members = append(members, member)
		}
		out["proxies"] = members
	}
	if len(members) == 0 && out["include-all"] != true && out["include-all-proxies"] != true {
		return nil, fmt.Errorf("%s：策略组至少需要一个显式成员或 include-all/include-all-proxies", label)
	}
	return out, nil
}
