package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const tunBootstrapTestSource = `mode: rule
proxies:
  - {name: node, type: ss, server: 192.0.2.1, port: 443, cipher: aes-128-gcm, password: test}
proxy-groups:
  - {name: 节点选择, type: select, proxies: [node]}
rule-providers:
  private: {type: http, behavior: domain, format: text, url: 'http://resource.invalid/private-rules', path: ./ruleset/private.list}
rules: ['RULE-SET,private,DIRECT', 'MATCH,DIRECT']
`

func TestTunRuleBootstrapProjection(t *testing.T) {
	source := []byte(tunBootstrapTestSource + `dns:
  enable: true
  nameserver: [223.5.5.5]
  proxy-server-nameserver: [1.1.1.1]
  nameserver-policy:
    '+.example.test': 1.0.0.1
    'RULE-SET:private': 8.8.8.8
    'node.test': 9.9.9.9
  proxy-server-nameserver-policy:
    'node.test': 1.0.0.1
hosts: {node.test: 192.0.2.1}
port: 23457
external-controller: '0.0.0.0:9090'
listeners: [{name: arbitrary, type: mixed, port: 23458}]
`)
	for _, existingAlias := range []bool{false, true} {
		input := source
		if existingAlias {
			var err error
			input, err = prepareTunRuleConfig(source, []CustomRule{{Type: "DOMAIN", Value: "example.test", Policy: unifiedProxyName, Enabled: true}})
			if err != nil {
				t.Fatal(err)
			}
		}
		config, err := renderTunRuleBootstrap(input, 23456)
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if yaml.Unmarshal(config, &got) != nil || got["mixed-port"] != 23456 || got["mode"] != "rule" || got["bind-address"] != "127.0.0.1" || got["allow-lan"] != false || got["external-controller"] != "" || got["external-ui"] != "" {
			t.Fatal("unsafe bootstrap listener projection")
		}
		for _, key := range []string{"tun", "rule-providers", "proxy-providers", "port", "socks-port", "listeners", "external-controller-tls", "external-controller-pipe"} {
			if _, present := got[key]; present {
				t.Fatalf("unsafe root option: %s", key)
			}
		}
		if rules, _ := got["rules"].([]any); len(rules) != 1 || rules[0] != "MATCH,"+unifiedProxyName {
			t.Fatal("download route does not use unified policy")
		}
		var alias bool
		for _, v := range got["proxy-groups"].([]any) {
			if v.(map[string]any)["name"] == unifiedProxyName {
				alias = true
			}
		}
		if !alias || got["hosts"] == nil {
			t.Fatal("unified policy or typed hosts missing")
		}
		dns := got["dns"].(map[string]any)
		if dns["enable"] != true || dns["enhanced-mode"] != "redir-host" || dns["ipv6"] != false || dns["use-system-hosts"] != false || dns["listen"] != nil || dns["fake-ip-range"] != nil || dns["proxy-server-nameserver"] == nil {
			t.Fatal("unsafe or missing download DNS")
		}
		root, _ := tunBundleDocument(config)
		policy := mappingValue(mappingValue(root, "dns"), "nameserver-policy")
		if len(policy.Content) != 4 || policy.Content[0].Value != "+.example.test" || policy.Content[2].Value != "node.test" {
			t.Fatal("ordinary DNS policy order changed")
		}
		for _, forbidden := range []string{"private-rules", "ruleset/private", "RULE-SET", "fake-ip-filter", "empty-fallback", "exclude-type"} {
			if strings.Contains(string(config), forbidden) {
				t.Fatalf("unavailable resource or generated option survived: %s", forbidden)
			}
		}
	}
	for _, port := range []int{-1, 0, 65536} {
		if _, err := renderTunRuleBootstrap(source, port); err == nil {
			t.Fatal("accepted invalid loopback port")
		}
	}
	circular := []byte(tunBootstrapTestSource + "dns:\n proxy-server-nameserver: [1.1.1.1]\n proxy-server-nameserver-policy: {'RULE-SET:private': 1.0.0.1}\n")
	if _, err := renderTunRuleBootstrap(circular, 23456); err == nil || !strings.Contains(err.Error(), "节点 DNS") {
		t.Fatal("circular node DNS dependency was silently changed")
	}
}

func TestTunResourceFailureKeepsLowestRealIndex(t *testing.T) {
	started := make(chan struct{}, 3)
	gate := make(chan struct{})
	go func() {
		for i := 0; i < 3; i++ {
			<-started
		}
		close(gate)
	}()
	_, err := prepareTunResourceBundleFromCache(context.Background(), []byte(`rule-providers:
  first: {type: http, behavior: domain, format: text, url: 'https://resource.invalid/1'}
  second: {type: http, behavior: domain, format: text, url: 'https://resource.invalid/2'}
  third: {type: http, behavior: domain, format: text, url: 'https://resource.invalid/3'}
rules: ['RULE-SET,first,DIRECT', 'RULE-SET,second,DIRECT', 'RULE-SET,third,DIRECT']
`), func(ctx context.Context, address string) ([]byte, error) {
		started <- struct{}{}
		<-gate
		if strings.HasSuffix(address, "/3") {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, errors.New("synthetic-secret-error")
	}, t.TempDir())
	var classified *tunResourcePreparationError
	if !errors.As(err, &classified) || classified.index != 1 || !classified.download || strings.Contains(err.Error(), "synthetic-secret") || strings.Contains(err.Error(), "尚未启动管理员组件") {
		t.Fatalf("nondeterministic or leaking failure: %v", err)
	}
}

type tunBootstrapFakeSession struct {
	endpoint *url.URL
	closed   int
	closeErr error
}

func (s *tunBootstrapFakeSession) proxy() *url.URL { return s.endpoint }
func (s *tunBootstrapFakeSession) Close(context.Context) error {
	s.closed++
	return s.closeErr
}

func TestTunPrepareResourcesCacheHasNoBootstrap(t *testing.T) {
	a := &Application{dataDir: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(a.dataDir, "ruleset"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.dataDir, "ruleset", "one.list")
	data := []byte("example.invalid\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	out, err := a.prepareTunResourcesWithBootstrap(context.Background(), tunTestCacheProviderInput("ruleset/one.list"), func(context.Context, string) ([]byte, error) {
		t.Fatal("validated cache fetched over network")
		return nil, nil
	}, func(context.Context, string, []byte) (tunRuleDownloadSession, error) {
		t.Fatal("validated cache started bootstrap")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, resources, err := unpackTunResourceBundle(out)
	if err != nil || len(resources) != 1 {
		t.Fatal("cache bundle invalid")
	}
	cached, _ := os.ReadFile(path)
	if string(cached) != string(data) {
		t.Fatal("original cache modified")
	}
}

func TestTunPrepareResourcesBootstrapLifecycle(t *testing.T) {
	for _, scenario := range []string{"success", "cancel", "http404", "invalid-content", "cleanup-failure"} {
		t.Run(scenario, func(t *testing.T) {
			a := &Application{dataDir: t.TempDir()}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch scenario {
				case "cancel":
					cancel()
					return
				case "http404":
					http.Error(w, "synthetic-private-body", 404)
				case "invalid-content":
					_, _ = w.Write([]byte("DOMAIN,unexpected-classical-rule\n"))
				default:
					_, _ = w.Write([]byte("example.invalid\n"))
				}
			}))
			defer server.Close()
			endpoint, _ := url.Parse(server.URL)
			session := &tunBootstrapFakeSession{endpoint: endpoint}
			if scenario == "cleanup-failure" {
				session.closeErr = errors.New("synthetic-cleanup-failure")
			}
			out, err := a.prepareTunResourcesWithBootstrap(ctx, []byte(tunBootstrapTestSource), func(context.Context, string) ([]byte, error) {
				return nil, errors.New("synthetic-direct-failure")
			}, func(context.Context, string, []byte) (tunRuleDownloadSession, error) { return session, nil })
			if session.closed != 1 || requests.Load() != 1 {
				t.Fatalf("session lifecycle mismatch: closed=%d requests=%d", session.closed, requests.Load())
			}
			switch scenario {
			case "success":
				if err != nil {
					t.Fatal(err)
				}
				if _, _, e := unpackTunResourceBundle(out); e != nil {
					t.Fatal("retry produced an invalid bundle")
				}
			case "cancel":
				if !errors.Is(err, errConnectionCancelled) {
					t.Fatalf("cancellation not retained: %v", err)
				}
			case "http404":
				if err == nil || !strings.Contains(err.Error(), "HTTP 404") || strings.Contains(err.Error(), "private") || len(out) != 0 {
					t.Fatalf("lost HTTP status or exposed private body: %v", err)
				}
			case "invalid-content":
				if err == nil || !strings.Contains(err.Error(), "内容校验失败") || len(out) != 0 {
					t.Fatalf("unsafe content accepted: %v", err)
				}
			case "cleanup-failure":
				if !errors.Is(err, session.closeErr) || len(out) != 0 {
					t.Fatal("continued with unconfirmed cleanup")
				}
			}
		})
	}
}

func TestTunPrepareResourcesDoesNotRetryInvalidOrCanceled(t *testing.T) {
	for _, scenario := range []string{"invalid-content", "cancel", "blocked", "deadline"} {
		t.Run(scenario, func(t *testing.T) {
			a := &Application{dataDir: t.TempDir()}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if scenario == "deadline" {
				var c context.CancelFunc
				ctx, c = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer c()
			}
			_, err := a.prepareTunResourcesWithBootstrap(ctx, []byte(tunBootstrapTestSource), func(context.Context, string) ([]byte, error) {
				switch scenario {
				case "cancel":
					cancel()
					return nil, context.Canceled
				case "blocked":
					return nil, errConnectionCancelled
				default:
					return []byte("DOMAIN,unexpected-classical-rule\n"), nil
				}
			}, func(context.Context, string, []byte) (tunRuleDownloadSession, error) {
				t.Fatal("invalid/canceled request started a bootstrap")
				return nil, nil
			})
			if err == nil {
				t.Fatal("invalid/canceled request succeeded")
			}
			if scenario == "deadline" && (!strings.Contains(err.Error(), "超时") || errors.Is(err, errConnectionCancelled)) {
				t.Fatal("deadline was mislabeled as user cancellation")
			}
		})
	}
}

func TestTunPrepareResourcesRejectedResponseHasNoBootstrap(t *testing.T) {
	for _, scenario := range []string{"html", "empty", "declared-limit", "streamed-limit"} {
		t.Run(scenario, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				switch scenario {
				case "html":
					w.Header().Set("Content-Type", "text/html")
					_, _ = w.Write([]byte("synthetic-private-response"))
				case "declared-limit":
					w.Header().Set("Content-Length", strconv.Itoa(tunBundleMaxResource+1))
				case "streamed-limit":
					w.(http.Flusher).Flush()
					chunk := make([]byte, 32<<10)
					for remaining := tunBundleMaxResource + 1; remaining > 0; {
						n := len(chunk)
						if remaining < n {
							n = remaining
						}
						if _, err := w.Write(chunk[:n]); err != nil {
							return
						}
						remaining -= n
					}
				}
			}))
			defer server.Close()
			source := []byte(strings.Replace(tunBootstrapTestSource, "http://resource.invalid/private-rules", server.URL, 1))
			a := &Application{dataDir: t.TempDir()}
			out, err := a.prepareTunResourcesWithBootstrap(context.Background(), source, fetchTunRuleResource, func(context.Context, string, []byte) (tunRuleDownloadSession, error) {
				t.Fatal("rejected HTTP content started a bootstrap")
				return nil, nil
			})
			var classified *tunResourcePreparationError
			if !errors.As(err, &classified) || classified.download || len(out) != 0 || strings.Contains(err.Error(), "synthetic-private") {
				t.Fatalf("rejected HTTP content misclassified: %v", err)
			}
		})
	}
}

// Opt-in real EXE acceptance, entirely isolated, with synthetic loopback traffic.
// This neither elevates, installs a TUN adapter nor touches the system proxy.
func TestTunRuleBootstrapNative(t *testing.T) {
	core := os.Getenv("MIHOMO_TEST_TUN_BOOTSTRAP_CORE")
	if core == "" {
		t.Skip("pinned bootstrap core not supplied")
	}
	if checkTunLauncherPrivilege() != nil {
		t.Fatal("native acceptance requires an unelevated process token")
	}
	root := os.Getenv("MIHOMO_TEST_TUN_BOOTSTRAP_EVIDENCE")
	if root == "" || checkBackupPath(root) != nil {
		t.Fatal("isolated evidence root required")
	}
	if err := os.MkdirAll(filepath.Join(root, "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(core)
	if err != nil {
		t.Fatal("cannot read pinned core")
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != tunCoreSHA256 {
		t.Fatal("pinned core mismatch")
	}
	copyPath := filepath.Join(root, "runtime", coreExecutable)
	if err := os.WriteFile(copyPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	var originCalls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originCalls.Add(1)
		_, _ = w.Write([]byte("example.invalid\n"))
	}))
	defer origin.Close()
	port := origin.Listener.Addr().(*net.TCPAddr).Port
	report := map[string]any{"coreSHA256": tunCoreSHA256, "launcherTokenElevated": false, "scope": "real ordinary-privilege core, synthetic loopback only; no TUN/UAC/system proxy", "passed": false}
	defer func() {
		report["passed"] = !t.Failed()
		report["originCalls"] = originCalls.Load()
		out, _ := json.MarshalIndent(report, "", "  ")
		if os.WriteFile(filepath.Join(root, "report.json"), append(out, '\n'), 0600) != nil {
			t.Error("cannot write sanitized report")
		}
	}()
	for _, route := range []string{"DIRECT", "REJECT"} {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		source := []byte("proxy-groups: [{name: 统一代理, type: select, proxies: [" + route + "]}]\nrules: ['MATCH,DIRECT']\n")
		process, err := startNativeTunRuleBootstrap(ctx, copyPath, source)
		if err != nil {
			cancel()
			t.Fatalf("native startup failed: %v", err)
		}
		p := process.(*tunRuleBootstrapProcess)
		before := originCalls.Load()
		body, fetchErr := fetchTunRuleResourceRoute(ctx, "http://127.0.0.1:"+strconv.Itoa(port)+"/resource", p.proxy())
		closeCtx, cancelClose := context.WithTimeout(context.Background(), tunRuleBootstrapStopWait)
		closeErr := p.Close(closeCtx)
		cancelClose()
		cancel()
		if closeErr != nil || processExists(p.pid) {
			t.Fatal("native process cleanup was not confirmed")
		}
		if route == "DIRECT" && (fetchErr != nil || string(body) != "example.invalid\n" || originCalls.Load() != before+1) {
			t.Fatal("native owned route did not fetch loopback resource")
		}
		if route == "REJECT" && (fetchErr == nil || originCalls.Load() != before) {
			t.Fatal("native route ignored the selected MATCH policy")
		}
		if entries, e := os.ReadDir(filepath.Join(root, ".cache", "tun-rule-download")); e != nil || len(entries) != 0 {
			t.Fatal("native staging was not removed")
		}
		report[route+"RouteVerified"] = true
	}
}
