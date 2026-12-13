package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Independent opt-in cache gate: reads every exact provider file without any
// network, core, TUN or cache writes. Reports only indexed counts/booleans.
func TestTunCachePrivateSubscription(t *testing.T) {
	source := os.Getenv("MIHOMO_TEST_TUN_SUBSCRIPTION")
	cacheRoot := os.Getenv("MIHOMO_TEST_TUN_CACHE_ROOT")
	if source == "" || cacheRoot == "" {
		t.Skip("private subscription and exact cache root not supplied")
	}
	evidence := os.Getenv("MIHOMO_TEST_TUN_AUDIT_ROOT")
	if evidence == "" || !filepath.IsAbs(evidence) {
		t.Fatal("absolute isolated evidence directory required")
	}
	if err := os.MkdirAll(evidence, 0700); err != nil {
		t.Fatal("isolated evidence unavailable")
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal("private source unavailable")
	}
	root, err := tunBundleDocument(raw)
	if err != nil {
		t.Fatal("private source malformed")
	}
	defs := mappingValue(root, "rule-providers")
	if defs == nil || defs.Kind != yaml.MappingNode || len(defs.Content)%2 != 0 || len(defs.Content)/2 > tunBundleMaxResources {
		t.Fatal("private definitions malformed")
	}
	type result struct {
		Index           int    `json:"index"`
		Format          string `json:"format"`
		Behavior        string `json:"behavior"`
		CacheBytes      int    `json:"cacheBytes"`
		CacheReadPassed bool   `json:"cacheReadPassed"`
		ValidatePassed  bool   `json:"validatePassed"`
		CacheUnchanged  bool   `json:"cacheUnchanged"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	results := make([]result, 0, len(defs.Content)/2)
	passed, total := 0, 0
	for i := 0; i < len(defs.Content); i += 2 {
		r := result{Index: i/2 + 1, Format: "unsupported", Behavior: "unsupported"}
		p, err := tunBundleParseSource(defs.Content[i+1])
		if tunStringIn(p.format, []string{"yaml", "text", "mrs"}) {
			r.Format = p.format
		}
		if tunStringIn(p.behavior, []string{"domain", "ipcidr", "classical"}) {
			r.Behavior = p.behavior
		}
		if err == nil {
			data, err := readTunCacheResourceContext(ctx, cacheRoot, p.path)
			if err == nil {
				r.CacheReadPassed, r.CacheBytes = true, len(data)
				canonical, err := tunBundleNormalize(ctx, p.behavior, p.format, data)
				r.ValidatePassed = err == nil
				total += len(canonical)
				after, e := readTunCacheResourceContext(ctx, cacheRoot, p.path)
				r.CacheUnchanged = e == nil && bytes.Equal(data, after)
			}
		}
		if r.CacheReadPassed && r.ValidatePassed && r.CacheUnchanged {
			passed++
		}
		results = append(results, r)
	}
	encoded, err := json.MarshalIndent(map[string]any{
		"sourceBytes": len(raw), "resourceCount": len(results), "validCacheCount": passed,
		"normalizedResourceBytes": total, "networkRequests": 0, "items": results,
	}, "", "  ")
	if err != nil || os.WriteFile(filepath.Join(evidence, "report.json"), append(encoded, '\n'), 0600) != nil {
		t.Fatal("sanitized evidence persistence failed")
	}
	if total > tunBundleMaxTotal || passed != len(results) {
		t.Fatalf("exact-cache gate incomplete: %d/%d passed", passed, len(results))
	}
	t.Logf("all %d exact cached resources validated; no network or cache writes", passed)
}
