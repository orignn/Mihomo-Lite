package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Opt-in private audit: do not log input values, URLs, provider names, or raw
// errors. Raw responses stay under an explicitly private, index-only cache.
func TestTunResourceAuditPrivateSubscription(t *testing.T) {
	source := os.Getenv("MIHOMO_TEST_TUN_SUBSCRIPTION")
	if source == "" {
		t.Skip("requires opt-in private subscription")
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal("private subscription unavailable")
	}
	root, err := tunBundleDocument(data)
	if err != nil {
		t.Fatal("private subscription document invalid")
	}
	defs := mappingValue(root, "rule-providers")
	if defs == nil || defs.Kind != yaml.MappingNode || len(defs.Content)/2 > tunBundleMaxResources {
		t.Fatal("private provider definitions invalid")
	}
	workspace, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal("audit workspace unavailable")
	}
	auditRoot := os.Getenv("MIHOMO_TEST_TUN_AUDIT_ROOT")
	if auditRoot == "" {
		auditRoot = filepath.Join(workspace, ".cache", "tests", "opt012", "resource-audit-20261205")
	} else if !filepath.IsAbs(auditRoot) {
		t.Fatal("audit root must be an absolute isolated path")
	}
	privateRoot := filepath.Join(auditRoot, "private-resources")
	if os.MkdirAll(privateRoot, 0700) != nil {
		t.Fatal("private audit directory unavailable")
	}
	ownedProxy := os.Getenv("MIHOMO_TEST_TUN_OWN_PROXY")
	var proxy *url.URL
	if ownedProxy != "" {
		proxy, err = url.Parse(ownedProxy)
		if err != nil || proxy.Scheme != "http" || proxy.Hostname() != "127.0.0.1" || (proxy.Path != "" && proxy.Path != "/") || proxy.RawQuery != "" || proxy.Fragment != "" || proxy.User != nil {
			t.Fatal("owned proxy must be an explicit loopback HTTP endpoint")
		}
	}
	type result struct {
		Index          int    `json:"index"`
		Format         string `json:"format"`
		Behavior       string `json:"behavior"`
		Bytes          int    `json:"bytes"`
		DownloadPassed bool   `json:"downloadPassed"`
		ValidatePassed bool   `json:"validatePassed"`
	}
	count := len(defs.Content) / 2
	results := make([]result, count)
	tasks := make(chan int, count)
	for i := 0; i < count; i++ {
		tasks <- i
	}
	close(tasks)
	var wg sync.WaitGroup
	var writeMu sync.Mutex
	writeFailed := false
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range tasks {
				r := result{Index: i + 1, Format: "unsupported", Behavior: "unsupported"}
				p, e := tunBundleParseSource(defs.Content[i*2+1])
				// Fixed enums only: unsupported input values must never enter the report.
				if tunStringIn(p.format, []string{"yaml", "text", "mrs"}) {
					r.Format = p.format
				}
				if tunStringIn(p.behavior, []string{"domain", "ipcidr", "classical"}) {
					r.Behavior = p.behavior
				}
				if e != nil {
					results[i] = r
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				var raw []byte
				if p.payload != nil {
					raw, e = yaml.Marshal(map[string]any{"payload": p.payload})
				} else if proxy != nil {
					raw, e = fetchTunRuleResourceRoute(ctx, p.url, proxy)
					if e != nil {
						// The first request may race a local core restart; retry once
						// through the same explicitly supplied loopback route.
						cancel()
						ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
						raw, e = fetchTunRuleResourceRoute(ctx, p.url, proxy)
					}
				} else {
					raw, e = fetchTunRuleResource(ctx, p.url)
				}
				if e == nil {
					r.DownloadPassed = true
					r.Bytes = len(raw)
					itemDir := filepath.Join(privateRoot, fmt.Sprintf("%02d", i+1))
					if os.MkdirAll(itemDir, 0700) != nil || os.WriteFile(filepath.Join(itemDir, "raw.bin"), raw, 0600) != nil {
						writeMu.Lock()
						writeFailed = true
						writeMu.Unlock()
					}
					validateCtx, validateCancel := context.WithTimeout(context.Background(), 15*time.Second)
					_, e = tunBundleNormalize(validateCtx, p.behavior, p.format, raw)
					validateCancel()
					r.ValidatePassed = e == nil
				}
				cancel()
				results[i] = r
			}
		}()
	}
	wg.Wait()
	encoded, err := json.MarshalIndent(results, "", "  ")
	if err != nil || os.WriteFile(filepath.Join(auditRoot, "report.json"), append(encoded, '\n'), 0600) != nil || writeFailed {
		t.Fatal("private audit result persistence failed")
	}
	downloaded, validated := 0, 0
	for _, r := range results {
		if r.DownloadPassed {
			downloaded++
		}
		if r.ValidatePassed {
			validated++
		}
	}
	t.Logf("audited %d definitions: downloaded %d, validated %d", count, downloaded, validated)
	if downloaded != count || validated != count {
		t.Fatalf("resource audit incomplete: %d download failures, %d validation failures after successful download", count-downloaded, downloaded-validated)
	}
}
