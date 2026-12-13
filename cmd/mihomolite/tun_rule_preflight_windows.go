package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// Validate nodes, selectors and ordinary rules before any resource fetch.
// A placeholder tests the RULE-SET policy without claiming to validate its data.
func prepareTunRuleProviders(ctx context.Context, content []byte) ([]byte, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	var doc, extra yaml.Node
	if decoder.Decode(&doc) != nil || len(doc.Content) != 1 || decoder.Decode(&extra) != io.EOF {
		return nil, errors.New("TUN 配置必须是单份有效的 YAML 映射")
	}
	root := doc.Content[0]
	fields, err := tunReadMapping(root, "TUN 配置", nil)
	if err != nil {
		return nil, err
	}
	provider := fields["rule-providers"]
	rules := fields["rules"]
	hasReference := false
	if rules != nil && rules.Kind == yaml.SequenceNode {
		for _, rule := range rules.Content {
			parts := strings.Split(rule.Value, ",")
			if strings.TrimSpace(parts[0]) != "RULE-SET" {
				continue
			}
			hasReference = true
			if rule.Kind != yaml.ScalarNode || rule.ShortTag() != "!!str" || len(parts) < 3 || len(parts) > 4 || (len(parts) == 4 && strings.TrimSpace(parts[3]) != "no-resolve") {
				return nil, errTunRuleProviders
			}
			rule.Value = "DOMAIN,tun-preflight.invalid," + strings.TrimSpace(parts[2])
		}
	}
	if !hasReference && (provider == nil || (provider.Kind == yaml.MappingNode && len(provider.Content) == 0)) {
		return content, nil
	}
	deleteMapping(root, "rule-providers")
	preview, err := yaml.Marshal(root)
	if err != nil {
		return nil, errTunRuleProviders
	}
	if _, err = renderTunProfile(preview, "MihomoLite-000000000000"); err != nil {
		return nil, err
	}
	return expandTunRuleProviders(ctx, content, fetchTunRuleResource)
}
