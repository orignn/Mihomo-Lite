package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// The only paths accepted here are identifiers from the independently verified
// resource snapshot. The helper writes these identifiers inside its new stage.
func projectTunBoundProviders(node *yaml.Node, resources []tunRuleResource) (map[string]any, error) {
	out := map[string]any{}
	if node == nil {
		if len(resources) != 0 {
			return nil, errTunRuleProviders
		}
		return out, nil
	}
	definitions, err := tunReadMapping(node, "TUN 规则快照", nil)
	if err != nil || len(definitions) != len(resources) {
		return nil, errTunRuleProviders
	}
	byID := map[string]tunRuleResource{}
	for index, r := range resources {
		if r.ID != fmt.Sprintf("r%04d", index) || len(r.Data) == 0 || len(r.Data) > 32<<20 {
			return nil, errTunRuleProviders
		}
		sum := sha256.Sum256(r.Data)
		if r.SHA256 != hex.EncodeToString(sum[:]) || !tunStringIn(r.Behavior, []string{"domain", "ipcidr", "classical"}) || !tunStringIn(r.Format, []string{"yaml", "text", "mrs"}) || r.Format == "mrs" && r.Behavior == "classical" {
			return nil, errTunRuleProviders
		}
		byID[r.ID] = r
	}
	used := map[string]bool{}
	for name, n := range definitions {
		if _, ok := tunReadString(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, 128); !ok {
			return nil, errTunRuleProviders
		}
		m, err := tunReadMapping(n, "TUN 规则快照", []string{"type", "behavior", "format", "path"})
		if err != nil || len(m) != 4 {
			return nil, errTunRuleProviders
		}
		kind, _ := tunReadString(m["type"], 16)
		id, _ := tunReadString(m["path"], 16)
		behavior, _ := tunReadString(m["behavior"], 16)
		format, _ := tunReadString(m["format"], 16)
		r, ok := byID[id]
		if kind != "file" || !ok || used[id] || behavior != r.Behavior || format != r.Format {
			return nil, errTunRuleProviders
		}
		used[id] = true
		out[name] = map[string]any{"type": "file", "behavior": behavior, "format": format, "path": id}
	}
	return out, nil
}

func projectTunBoundRules(node *yaml.Node, policies map[string]bool, providers map[string]any) ([]string, error) {
	if len(providers) == 0 {
		return tunProjectRules(node, policies)
	}
	list, err := tunReadSequence(node, "TUN 规则", tunMaxRules)
	if err != nil {
		return nil, err
	}
	preview := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	originals := map[int]string{}
	for index, n := range list {
		text, ok := tunReadString(n, 1024)
		if !ok {
			return nil, errTunRuleProviders
		}
		parts := strings.Split(text, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if parts[0] == "RULE-SET" {
			if len(parts) < 3 || len(parts) > 4 || providers[parts[1]] == nil || !policies[parts[2]] || len(parts) == 4 && parts[3] != "no-resolve" {
				return nil, errors.New("TUN RULE-SET 引用、策略或参数无效")
			}
			originals[index] = strings.Join(parts, ",")
			preview.Content = append(preview.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "DOMAIN,tun-preview.invalid," + parts[2]})
		} else {
			preview.Content = append(preview.Content, n)
		}
	}
	rules, err := tunProjectRules(preview, policies)
	if err != nil {
		return nil, err
	}
	for index, rule := range originals {
		rules[index] = rule
	}
	return rules, nil
}
