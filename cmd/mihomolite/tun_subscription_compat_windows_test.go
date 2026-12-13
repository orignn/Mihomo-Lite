package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Opt-in private fixture. Only counts and booleans are written to the report;
// core output stays private because parser errors may contain subscriber data.
func TestTunWholeSubscriptionCompatibility(t *testing.T) {
	source := os.Getenv("MIHOMO_TEST_TUN_SUBSCRIPTION")
	if source == "" {
		t.Skip("private subscription fixture not supplied")
	}
	evidence := os.Getenv("MIHOMO_TEST_TUN_EVIDENCE")
	if evidence == "" {
		t.Fatal("isolated evidence directory required")
	}
	if err := os.MkdirAll(evidence, 0700); err != nil {
		t.Fatal("cannot create isolated evidence")
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal("cannot read private fixture")
	}
	structureOnly := os.Getenv("MIHOMO_TEST_TUN_STRUCTURE_ONLY") == "1"
	cacheOnly := os.Getenv("MIHOMO_TEST_TUN_CACHE_ONLY") == "1"
	cacheRoot := os.Getenv("MIHOMO_TEST_TUN_CACHE_ROOT")
	var fetchAttempts atomic.Int32
	report := map[string]any{
		"sourceBytes": len(raw), "nonResourcePreflight": false, "resourcePreparation": false,
		"realRuleContent": !structureOnly, "cacheOnly": cacheOnly,
	}
	defer func() {
		report["resourceFetchAttempts"] = fetchAttempts.Load()
		if cacheOnly {
			report["resourceNetworkRequests"] = 0
		}
		b, _ := json.MarshalIndent(report, "", "  ")
		if os.WriteFile(filepath.Join(evidence, "report.json"), append(b, '\n'), 0600) != nil {
			t.Error("cannot save sanitized report")
		}
	}()
	if cacheOnly && (cacheRoot == "" || structureOnly) {
		t.Fatal("cache-only gate requires real resources and an exact cache root")
	}
	if err := preflightTunResourceConfig(raw); err != nil {
		t.Fatalf("whole non-resource preflight: %v", err)
	}
	report["nonResourcePreflight"] = true
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	fetch := fetchTunRuleResource
	if endpoint := os.Getenv("MIHOMO_TEST_TUN_OWN_PROXY"); endpoint != "" {
		proxy, e := url.Parse(endpoint)
		if e != nil || proxy.Scheme != "http" || proxy.Hostname() != "127.0.0.1" || (proxy.Path != "" && proxy.Path != "/") || proxy.RawQuery != "" || proxy.Fragment != "" || proxy.User != nil {
			t.Fatal("test proxy must be an explicit loopback HTTP endpoint")
		}
		fetch = func(ctx context.Context, address string) ([]byte, error) {
			return fetchTunRuleResourceRoute(ctx, address, proxy)
		}
	}
	if structureOnly {
		// This separate structural gate deliberately substitutes payloads. Its
		// report can never establish compatibility with the real rule content.
		sample, e := os.ReadFile(os.Getenv("MIHOMO_TEST_TUN_MRS_SAMPLE"))
		if e != nil {
			t.Fatal("structural MRS sample unavailable")
		}
		root, e := tunBundleDocument(raw)
		if e != nil {
			t.Fatal("invalid fixture")
		}
		defs := mappingValue(root, "rule-providers")
		payloads := map[string][]byte{}
		for i := 0; i < len(defs.Content); i += 2 {
			p, e := tunBundleParseSource(defs.Content[i+1])
			if e != nil {
				t.Fatal("invalid source")
			}
			if p.format == "mrs" && p.behavior == "domain" {
				payloads[p.url] = sample
			} else if p.format == "mrs" && p.behavior == "ipcidr" {
				ip := tunMRSTestHeader(1, 1)
				binary.Write(ip, binary.BigEndian, int64(1))
				for _, address := range []string{"192.0.2.0", "192.0.2.255"} {
					a := netip.MustParseAddr(address).As16()
					ip.Write(a[:])
				}
				payloads[p.url] = tunMRSTestCompress(t, ip.Bytes())
			} else if p.format == "text" && p.behavior == "classical" {
				payloads[p.url] = []byte("DOMAIN,structural-test.invalid\n")
			} else {
				t.Fatal("unsupported structural sample category")
			}
		}
		fetch = func(_ context.Context, address string) ([]byte, error) { return payloads[address], nil }
		cacheRoot = ""
	}
	actualFetch := fetch
	fetch = func(ctx context.Context, address string) ([]byte, error) {
		fetchAttempts.Add(1)
		if cacheOnly {
			return nil, errors.New("cache-only gate forbids network")
		}
		return actualFetch(ctx, address)
	}
	bundle, err := prepareTunResourceBundleFromCache(ctx, raw, fetch, cacheRoot)
	report["resourcePreparation"] = err == nil
	if err != nil {
		t.Fatalf("complete resource preparation failed: %v", err)
	}
	if cacheOnly && fetchAttempts.Load() != 0 {
		t.Fatal("complete exact-cache gate tried to fetch a resource")
	}
	config, resources, err := unpackTunResourceBundle(bundle)
	if err != nil {
		t.Fatal("helper snapshot validation failed")
	}
	report["helperSnapshotValidation"] = true
	report["resourceCount"] = len(resources)
	if cacheOnly {
		root, err := tunBundleDocument(raw)
		if err != nil {
			t.Fatal("invalid original document")
		}
		defs := mappingValue(root, "rule-providers")
		if defs == nil || len(defs.Content)/2 != len(resources) {
			t.Fatal("resource identities changed")
		}
		preserved := true
		for i := range resources {
			p, err := tunBundleParseSource(defs.Content[i*2+1])
			if err != nil {
				t.Fatal("invalid original resource")
			}
			original, err := readTunCacheResourceContext(ctx, cacheRoot, p.path)
			if err != nil {
				t.Fatal("exact original cache unavailable")
			}
			canonical, err := tunBundleNormalize(ctx, p.behavior, p.format, original)
			preserved = preserved && err == nil && resources[i].Format == p.format && resources[i].Behavior == p.behavior && bytes.Equal(canonical, resources[i].Data)
		}
		report["exactCacheContentPreserved"] = preserved
		if !preserved {
			t.Fatal("snapshot changed the actual cached rule content")
		}
	}
	rendered, err := renderTunProfileResources(config, "MihomoLite-0123456789ab", resources)
	if err != nil {
		t.Fatalf("whole projection: %v", err)
	}
	var original, projected map[string]any
	if yaml.Unmarshal(raw, &original) != nil || yaml.Unmarshal(rendered, &projected) != nil {
		t.Fatal("invalid fixture/output")
	}
	for _, key := range []string{"proxies", "proxy-groups", "rules", "hosts", "tcp-concurrent", "unified-delay"} {
		if _, present := original[key]; !present && key != "proxies" && key != "proxy-groups" && key != "rules" {
			continue
		}
		preserved := reflect.DeepEqual(original[key], projected[key])
		report[key+"Preserved"] = preserved
		if !preserved {
			t.Fatalf("%s semantics changed", key)
		}
	}
	for _, key := range []string{"proxies", "proxy-groups", "rules"} {
		rows, _ := original[key].([]any)
		report[key+"Count"] = len(rows)
	}
	processMode, _ := original["find-process-mode"].(string)
	if processMode == "" {
		processMode = "strict"
	}
	report["processModePreserved"] = projected["find-process-mode"] == strings.ToLower(processMode)
	if report["processModePreserved"] != true {
		t.Fatal("process rules were silently disabled")
	}
	originalDNS, _ := original["dns"].(map[string]any)
	projectedDNS, _ := projected["dns"].(map[string]any)
	dnsPreserved := true
	for key, value := range originalDNS {
		if tunStringIn(key, []string{"enable", "ipv6", "enhanced-mode", "fake-ip-range", "fake-ip-range6", "listen", "listen-routing-mark"}) {
			continue
		}
		dnsPreserved = dnsPreserved && reflect.DeepEqual(value, projectedDNS[key])
	}
	report["dnsBehaviorPreserved"] = dnsPreserved
	if !dnsPreserved {
		t.Fatal("DNS resolver, policy, fake-IP filter or cache behavior changed")
	}
	originalNode, _ := tunBundleDocument(raw)
	projectedNode, _ := tunBundleDocument(rendered)
	orderPreserved := true
	for _, field := range []string{"nameserver-policy", "proxy-server-nameserver-policy"} {
		orderPreserved = orderPreserved && tunTestPolicyOrderEqual(mappingValue(mappingValue(originalNode, "dns"), field), mappingValue(mappingValue(projectedNode, "dns"), field))
	}
	report["dnsPolicyOrderPreserved"] = orderPreserved
	if !orderPreserved {
		t.Fatal("DNS native policy priority was reordered")
	}
	report["explicitSafetyAdjustments"] = []string{"owned-ipv4-fake-ip-topology", "no-control-or-inbound-listeners", "no-system-hosts-file", "ephemeral-session-persistence", "local-snapshots-no-provider-refresh"}
	core := os.Getenv("MIHOMO_TEST_TUN_CONFIG_CORE")
	if core == "" {
		t.Fatal("pinned core required for whole compatibility gate")
	}
	b, err := os.ReadFile(core)
	if err != nil {
		t.Fatal("cannot read pinned core")
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != tunCoreSHA256 {
		t.Fatal("core pin mismatch")
	}
	stage := filepath.Join(evidence, "core-parse")
	if os.Mkdir(stage, 0700) != nil {
		t.Fatal("fresh stage required")
	}
	for _, r := range resources {
		if os.WriteFile(filepath.Join(stage, r.ID), r.Data, 0600) != nil {
			t.Fatal("write resource failed")
		}
	}
	configPath := filepath.Join(stage, "private-rendered.yaml")
	if os.WriteFile(configPath, rendered, 0600) != nil {
		t.Fatal("write rendered fixture failed")
	}
	cmd := exec.CommandContext(ctx, core, "-t", "-d", stage, "-f", configPath)
	cmd.Dir = stage
	cmd.Env = minimalTunTestEnvironment()
	cmd.Stdin = bytes.NewReader(nil)
	output, err := cmd.CombinedOutput()
	_ = os.WriteFile(filepath.Join(evidence, "private-core-output.log"), output, 0600)
	report["pinnedCoreParser"] = err == nil
	if err != nil {
		t.Fatal("pinned core rejected complete configuration; private details suppressed")
	}
}

func tunTestPolicyOrderEqual(a, b *yaml.Node) bool {
	if a == nil {
		return b == nil
	}
	if b == nil || a.Kind != yaml.MappingNode || b.Kind != yaml.MappingNode || len(a.Content) != len(b.Content) {
		return false
	}
	for i := 0; i < len(a.Content); i += 2 {
		if a.Content[i].Value != b.Content[i].Value {
			return false
		}
	}
	return true
}

func minimalTunTestEnvironment() []string {
	var env []string
	for _, key := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP"} {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	return env
}
