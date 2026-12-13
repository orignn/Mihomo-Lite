package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	tunMaxRuleProviders     = 32
	tunMaxRuleProviderBytes = 1 << 20
	tunMaxRuleProviderTotal = 4 << 20
)

var errTunRuleProviders = errors.New("TUN 规则集展开失败：配置、规则集类型、选项或内容不受支持，或超过安全限制")

type tunRuleProvider struct {
	kind, behavior, format, url string
	payload                     *yaml.Node
}

// expandTunRuleProviders runs only in the ordinary launcher. It never reads a
// provider path; only URL bytes are passed to fetch. The returned configuration
// still needs renderTunProfile before it can cross the privilege boundary.
func expandTunRuleProviders(ctx context.Context, content []byte, fetch func(context.Context, string) ([]byte, error)) ([]byte, error) {
	out, err := tunExpandRuleProviders(ctx, content, fetch)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errTunRuleProviders
	}
	return out, nil
}

func tunRuleProviderDocument(data []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || decoder.Decode(&extra) != io.EOF {
		return nil, errTunRuleProviders
	}
	if err := tunRuleProviderTree(doc.Content[0], 0); err != nil {
		return nil, err
	}
	if _, err := tunReadMapping(doc.Content[0], "TUN 规则集", nil); err != nil {
		return nil, err
	}
	return doc.Content[0], nil
}

// Inspect even discarded fields: aliases, duplicate keys, merge keys and
// custom tags must not acquire a different meaning during re-serialization.
func tunRuleProviderTree(n *yaml.Node, depth int) error {
	if n == nil || depth > 64 || n.Kind == yaml.AliasNode || n.Anchor != "" {
		return errTunRuleProviders
	}
	switch n.Kind {
	case yaml.MappingNode:
		if _, err := tunReadMapping(n, "TUN 规则集", nil); err != nil {
			return err
		}
	case yaml.SequenceNode:
		if n.ShortTag() != "!!seq" {
			return errTunRuleProviders
		}
	case yaml.ScalarNode:
		if !tunStringIn(n.ShortTag(), []string{"!!str", "!!bool", "!!int", "!!float", "!!null", "!!timestamp"}) {
			return errTunRuleProviders
		}
	default:
		return errTunRuleProviders
	}
	for _, child := range n.Content {
		if err := tunRuleProviderTree(child, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func tunParseRuleProvider(n *yaml.Node) (tunRuleProvider, error) {
	var p tunRuleProvider
	m, err := tunReadMapping(n, "TUN 规则集", []string{"type", "behavior", "format", "url", "path", "interval", "payload"})
	if err != nil {
		return p, err
	}
	p.kind, _ = tunReadString(m["type"], 16)
	p.behavior, _ = tunReadString(m["behavior"], 16)
	p.format = "yaml"
	if m["format"] != nil {
		p.format, _ = tunReadString(m["format"], 16)
	}
	if !tunStringIn(p.kind, []string{"http", "inline"}) || !tunStringIn(p.behavior, []string{"domain", "ipcidr", "classical"}) || !tunStringIn(p.format, []string{"yaml", "text"}) {
		return p, errTunRuleProviders
	}
	if p.kind == "inline" {
		if m["url"] != nil || m["path"] != nil || m["interval"] != nil {
			return p, errTunRuleProviders
		}
		if _, err := tunReadSequence(m["payload"], "TUN 规则集", tunMaxRules); err != nil {
			return p, err
		}
		p.payload = m["payload"]
	} else {
		if m["payload"] != nil {
			return p, errTunRuleProviders
		}
		p.url, _ = tunReadString(m["url"], 8192)
		if _, err := normalizeSubscriptionURL(p.url); err != nil {
			return p, errTunRuleProviders
		}
		// These are ordinary-launcher cache metadata, never file input or output.
		if n := m["path"]; n != nil {
			if _, ok := tunReadString(n, 4096); !ok {
				return p, errTunRuleProviders
			}
		}
		if n := m["interval"]; n != nil {
			if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" || len(n.Value) > 10 || strings.Trim(n.Value, "0123456789") != "" {
				return p, errTunRuleProviders
			}
		}
	}
	return p, nil
}

func tunExpandRuleProviders(ctx context.Context, content []byte, fetch func(context.Context, string) ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(content) == 0 || len(content) > tunMaxProfileBytes {
		return nil, errTunRuleProviders
	}
	root, err := tunRuleProviderDocument(content)
	if err != nil {
		return nil, err
	}
	m, _ := tunReadMapping(root, "TUN 配置", nil)
	providers := map[string]tunRuleProvider{}
	if n := m["rule-providers"]; n != nil {
		definitions, err := tunReadMapping(n, "TUN 规则集", nil)
		if err != nil || len(definitions) > tunMaxRuleProviders {
			return nil, errTunRuleProviders
		}
		for name, definition := range definitions {
			p, err := tunParseRuleProvider(definition)
			if err != nil {
				return nil, err
			}
			providers[name] = p
		}
	}
	policies := map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true}
	for _, key := range []string{"proxies", "proxy-groups"} {
		if n := m[key]; n != nil {
			list, err := tunReadSequence(n, "TUN 策略", tunMaxProxies+tunMaxGroups)
			if err != nil {
				return nil, err
			}
			for _, node := range list {
				entry, err := tunReadMapping(node, "TUN 策略", nil)
				if err != nil {
					return nil, err
				}
				name, err := tunNewPolicyName(entry["name"], "TUN 策略")
				if err != nil || policies[name] {
					return nil, errTunRuleProviders
				}
				policies[name] = true
			}
		}
	}
	rules, err := tunReadSequence(m["rules"], "TUN 规则", tunMaxRules)
	if err != nil {
		return nil, err
	}
	result := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	cache := map[string][]string{}
	total := 0
	for _, node := range rules {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		value, ok := tunReadString(node, 1024)
		if !ok {
			return nil, errTunRuleProviders
		}
		parts := strings.Split(value, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if parts[0] != "RULE-SET" {
			result.Content = append(result.Content, node)
		} else {
			if len(parts) < 3 || len(parts) > 4 || !policies[parts[2]] || (len(parts) == 4 && parts[3] != "no-resolve") {
				return nil, errTunRuleProviders
			}
			p, exists := providers[parts[1]]
			if !exists {
				return nil, errTunRuleProviders
			}
			entries, cached := cache[parts[1]]
			if !cached {
				var data []byte
				if p.kind == "inline" {
					data, err = yaml.Marshal(p.payload)
				} else {
					if fetch == nil {
						return nil, errTunRuleProviders
					}
					data, err = fetch(ctx, p.url)
				}
				if err != nil {
					return nil, errTunRuleProviders
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				total += len(data)
				if len(data) == 0 || len(data) > tunMaxRuleProviderBytes || total > tunMaxRuleProviderTotal {
					return nil, errTunRuleProviders
				}
				entries, err = tunRuleProviderEntries(ctx, p, data)
				if err != nil {
					return nil, err
				}
				cache[parts[1]] = entries
			}
			if len(result.Content)+len(entries) > tunMaxRules {
				return nil, errTunRuleProviders
			}
			for _, entry := range entries {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				rule := entry + "," + parts[2]
				if len(parts) == 4 && strings.HasPrefix(entry, "IP-CIDR,") {
					rule += ",no-resolve"
				}
				result.Content = append(result.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rule})
			}
		}
		if len(result.Content) > tunMaxRules {
			return nil, errTunRuleProviders
		}
	}
	projected, err := tunProjectRules(result, policies)
	if err != nil {
		return nil, err
	}
	result.Content = nil
	for _, rule := range projected {
		result.Content = append(result.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rule})
	}
	deleteMapping(root, "rule-providers")
	setMapping(root, "rules", result)
	out, err := yaml.Marshal(root)
	if err != nil || len(out) > tunMaxProfileBytes {
		return nil, errTunRuleProviders
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func tunRuleProviderEntries(ctx context.Context, p tunRuleProvider, data []byte) ([]string, error) {
	var values []string
	if p.kind == "inline" || p.format == "yaml" {
		n := p.payload
		if p.kind != "inline" {
			root, err := tunRuleProviderDocument(data)
			if err != nil {
				return nil, err
			}
			m, err := tunReadMapping(root, "TUN 规则集", []string{"payload"})
			if err != nil {
				return nil, err
			}
			n = m["payload"]
		}
		list, err := tunReadSequence(n, "TUN 规则集", tunMaxRules)
		if err != nil {
			return nil, err
		}
		for _, item := range list {
			value, ok := tunReadString(item, 1024)
			if !ok {
				return nil, errTunRuleProviders
			}
			values = append(values, value)
		}
	} else {
		if !utf8.Valid(data) {
			return nil, errTunRuleProviders
		}
		for _, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if len(values) >= tunMaxRules {
				return nil, errTunRuleProviders
			}
			values = append(values, line)
		}
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		value = strings.TrimSpace(value)
		if value == "" || len(value) > 1024 {
			return nil, errTunRuleProviders
		}
		var rule string
		switch p.behavior {
		case "domain":
			kind := "DOMAIN"
			if strings.HasPrefix(value, "+.") {
				kind = "DOMAIN-SUFFIX"
				value = strings.TrimPrefix(value, "+.")
			} else if strings.HasPrefix(value, ".") {
				return nil, errTunRuleProviders
			} // Upstream '.' matches subdomains only; suffix would also match the root.
			if !tunDNSName(value) || strings.Contains(value, "*") {
				return nil, errTunRuleProviders
			}
			rule = kind + "," + value
		case "ipcidr":
			rule = "IP-CIDR," + value
		case "classical":
			parts := strings.Split(value, ",")
			if len(parts) != 2 {
				return nil, errTunRuleProviders
			}
			for i := range parts {
				parts[i] = strings.TrimSpace(parts[i])
			}
			if !tunStringIn(parts[0], []string{"DOMAIN", "DOMAIN-SUFFIX", "DOMAIN-KEYWORD", "IP-CIDR"}) {
				return nil, errTunRuleProviders
			}
			rule = strings.Join(parts, ",")
		}
		// Check each entry even if it is empty or shadowed by an earlier rule.
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: rule + ",DIRECT"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "MATCH,DIRECT"},
		}}
		validated, err := tunProjectRules(n, map[string]bool{"DIRECT": true})
		if err != nil {
			return nil, err
		}
		out = append(out, strings.TrimSuffix(validated[0], ",DIRECT"))
	}
	return out, nil
}
