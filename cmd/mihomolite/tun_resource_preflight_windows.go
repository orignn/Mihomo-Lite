package main

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Validate nodes/groups/rules AND DNS references before any resource access.
// Source providers are represented only by typed, inert preview identities here;
// the helper never consumes these previews and revalidates the real snapshot.
func preflightTunResourceConfig(content []byte) error {
	if len(content) == 0 || len(content) > tunMaxProfileBytes {
		return errTunRuleProviders
	}
	root, err := tunRuleProviderDocument(content)
	if err != nil {
		return err
	}
	m, err := tunReadMapping(root, "TUN 配置", nil)
	if err != nil {
		return err
	}
	providers := map[string]any{}
	if defs := m["rule-providers"]; defs != nil {
		if _, err := tunReadMapping(defs, "TUN 规则集", nil); err != nil || len(defs.Content)/2 > tunBundleMaxResources {
			return errTunRuleProviders
		}
		for i := 0; i < len(defs.Content); i += 2 {
			name, ok := tunReadString(defs.Content[i], 128)
			p, err := tunBundleParseSource(defs.Content[i+1])
			if !ok || err != nil {
				return errTunRuleProviders
			}
			providers[name] = map[string]any{"type": "file", "behavior": p.behavior, "format": p.format, "path": fmt.Sprintf("r%04d", i/2)}
		}
	}
	if err := tunBundleRuleReferences(root); err != nil {
		return errTunRuleProviders
	}
	if list := m["rules"]; list != nil && list.Kind == yaml.SequenceNode {
		for _, n := range list.Content {
			if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
				return errTunRuleProviders
			}
			parts := strings.Split(n.Value, ",")
			for i := range parts {
				parts[i] = strings.TrimSpace(parts[i])
			}
			if parts[0] != "RULE-SET" {
				continue
			}
			if len(parts) < 3 || len(parts) > 4 || len(parts) == 4 && parts[3] != "no-resolve" {
				return errTunRuleProviders
			}
			n.Value = "DOMAIN,tun-preview.invalid," + parts[2]
		}
	}
	deleteMapping(root, "rule-providers")
	// DNS consumes provider references too. Check it after the policy identities
	// have been validated by the ordinary non-resource projection, not with a
	// fabricated rule payload or by weakening the privileged renderer's checks.
	deleteMapping(root, "dns")
	preview, err := yaml.Marshal(root)
	if err != nil {
		return errTunRuleProviders
	}
	validated, err := renderTunProfile(preview, "MihomoLite-000000000000")
	if err != nil {
		return err
	}
	var config map[string]any
	if err := yaml.Unmarshal(validated, &config); err != nil {
		return errTunRuleProviders
	}
	policies := map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true, "COMPATIBLE": true, "PASS": true, "PASS-RULE": true}
	for _, key := range []string{"proxies", "proxy-groups"} {
		rows, _ := config[key].([]any)
		for _, value := range rows {
			row, _ := value.(map[string]any)
			name, _ := row["name"].(string)
			policies[name] = true
		}
	}
	_, err = projectTunDNS(m["dns"], policies, providers)
	return err
}
