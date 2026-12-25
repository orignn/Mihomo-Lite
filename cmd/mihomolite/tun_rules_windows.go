package main

import (
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
)

// prepareTunRuleConfig adds the same generated policy as system mode, then
// projects only its static selector fields. User-supplied selector options are
// retained so the TUN privilege boundary can reject unsupported behavior.
func prepareTunRuleConfig(content []byte, custom []CustomRule) ([]byte, error) {
	var doc yaml.Node
	if yaml.Unmarshal(content, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("无法读取 TUN 配置")
	}
	root := doc.Content[0]
	// Avoid changing configurations which do not use the generated policy.
	needed := false
	for _, rule := range custom {
		if rule.Enabled && rule.Policy == unifiedProxyName {
			needed = true
		}
	}
	if needed {
		if err := ensureTunUnifiedProxy(root); err != nil {
			return nil, err
		}
	}
	if err := mergeCustomRules(root, custom); err != nil {
		var compatibility *customPolicyCompatibilityError
		if errors.As(err, &compatibility) {
			return nil, fmt.Errorf("TUN 自定义规则不兼容：%s", compatibility.Error())
		}
		return nil, errors.New("TUN 自定义规则合并失败，请检查原配置的 rules 是否为列表")
	}
	out, err := yaml.Marshal(root)
	if err != nil || len(out) > tunMaxProfileBytes {
		return nil, errors.New("TUN 配置无效或超过 4 MiB")
	}
	return out, nil
}

// Only generator-owned compatibility fields are removed. Explicit options on
// original groups remain subject to the same typed TUN projection.
func ensureTunUnifiedProxy(root *yaml.Node) error {
	explicitFallback := map[string]bool{}
	if groups := mappingValue(root, "proxy-groups"); groups != nil && groups.Kind == yaml.SequenceNode {
		for _, g := range groups.Content {
			if name := mappingValue(g, "name"); name != nil && mappingValue(g, "empty-fallback") != nil {
				explicitFallback[name.Value] = true
			}
		}
	}
	if err := ensureUnifiedProxy(root); err != nil {
		return errors.New("无法为 TUN 生成统一代理，请检查节点、策略组及保留名称冲突")
	}
	if groups := mappingValue(root, "proxy-groups"); groups != nil {
		for _, g := range groups.Content {
			name := mappingValue(g, "name")
			if name == nil {
				continue
			}
			if name.Value == unifiedProxyName {
				deleteMapping(g, "empty-fallback")
				deleteMapping(g, "exclude-type")
			} else if !explicitFallback[name.Value] {
				deleteMapping(g, "empty-fallback")
			}
		}
	}
	deleteMapping(root, unifiedProxyMarker)
	return nil
}
