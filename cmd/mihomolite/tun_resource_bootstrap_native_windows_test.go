package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// This opt-in acceptance exercises a real Shadowsocks node, served by a second
// pinned core bound only to loopback. The first acquisition is deliberately
// failed by injection; all subsequent resource HTTP traffic crosses the real
// downloader and real SS node. No external DNS, TUN, UAC or system proxy is used.
func TestTunRuleBootstrapNativeEmptyCache(t *testing.T) {
	core := os.Getenv("MIHOMO_TEST_TUN_BOOTSTRAP_CORE")
	if core == "" {
		t.Skip("pinned bootstrap core not supplied")
	}
	if checkTunLauncherPrivilege() != nil {
		t.Fatal("native acceptance requires an unelevated process token")
	}
	root := os.Getenv("MIHOMO_TEST_TUN_BOOTSTRAP_EVIDENCE")
	if root == "" || !filepath.IsAbs(root) || checkBackupPath(root) != nil {
		t.Fatal("isolated absolute evidence root required")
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
	report := map[string]any{
		"coreSHA256":            tunCoreSHA256,
		"launcherTokenElevated": false,
		"scope":                 "real ordinary-privilege downloader and Shadowsocks server; synthetic loopback only; initial acquisition failure injected; no TUN/UAC/system proxy",
		"scenarios":             map[string]any{},
		"passed":                false,
	}
	defer func() {
		report["passed"] = !t.Failed()
		out, _ := json.MarshalIndent(report, "", "  ")
		if os.WriteFile(filepath.Join(root, "report.json"), append(out, '\n'), 0600) != nil {
			t.Error("cannot write sanitized report")
		}
	}()

	reservation, err := net.Listen("tcp4", loopbackAddr(0))
	if err != nil {
		t.Fatal(err)
	}
	ssPort := reservation.Addr().(*net.TCPAddr).Port
	stageRoot := filepath.Join(root, ".cache", "tun-rule-download")
	if err := os.MkdirAll(stageRoot, 0700); err != nil {
		reservation.Close()
		t.Fatal(err)
	}
	stage, err := os.MkdirTemp(stageRoot, "run-ss-")
	if err != nil {
		reservation.Close()
		t.Fatal(err)
	}
	serverConfig := fmt.Sprintf(`mode: rule
log-level: silent
allow-lan: false
bind-address: 127.0.0.1
mixed-port: 0
external-controller: ''
external-ui: ''
ipv6: false
geo-auto-update: false
profile: {store-selected: false, store-fake-ip: false}
dns: {enable: false, use-system-hosts: false}
listeners:
  - {name: synthetic-ss, type: shadowsocks, listen: 127.0.0.1, port: %d, cipher: aes-128-gcm, password: synthetic-password, udp: false}
rules: ['MATCH,DIRECT']
`, ssPort)
	if os.WriteFile(filepath.Join(stage, "runtime.yaml"), []byte(serverConfig), 0600) != nil {
		reservation.Close()
		t.Fatal("cannot write synthetic server configuration")
	}
	reservation.Close()
	server, err := launchTunRuleBootstrap(copyPath, stage, ssPort)
	if err != nil {
		_ = removeTunRuleBootstrapStage(stage)
		t.Fatal("synthetic SS server failed to start")
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), tunRuleBootstrapStopWait)
		defer cancel()
		if server.Close(ctx) != nil || processExists(server.pid) {
			t.Error("synthetic SS server cleanup unconfirmed")
		}
		entries, err := os.ReadDir(stageRoot)
		if err != nil || len(entries) != 0 {
			t.Error("native empty-cache staging was not removed")
		}
	}()
	readyCtx, cancelReady := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelReady()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for checkCoreListener(ssPort, server.pid) != nil {
		select {
		case <-server.done:
			t.Fatal("synthetic SS server exited before readiness")
		case <-readyCtx.Done():
			t.Fatal("synthetic SS server readiness timed out")
		case <-ticker.C:
		}
	}

	for _, scenario := range []string{"complete-32", "http404", "cancel", "wrong-node-password"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var originCalls, directAttempts atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				originCalls.Add(1)
				switch scenario {
				case "http404":
					http.Error(w, "synthetic-private-response", http.StatusNotFound)
				case "cancel":
					cancel()
					<-r.Context().Done()
				default:
					_, _ = w.Write([]byte("example.invalid\n"))
				}
			}))
			defer origin.Close()
			count := 1
			if scenario == "complete-32" {
				count = 32
			}
			password := "synthetic-password"
			if scenario == "wrong-node-password" {
				password = "synthetic-wrong-password"
			}
			var source strings.Builder
			// Pinned Mihomo has an internal localhost mapping even with OS hosts
			// disabled. Keep the production node/hosts IP boundary unchanged.
			fmt.Fprintf(&source, "mode: rule\nproxies:\n - {name: node, type: ss, server: localhost, port: %d, cipher: aes-128-gcm, password: %s}\nproxy-groups:\n - {name: 统一代理, type: select, proxies: [node]}\nrule-providers:\n", ssPort, password)
			for i := 0; i < count; i++ {
				fmt.Fprintf(&source, " r%d: {type: http, behavior: domain, format: text, url: '%s/r%d', path: ruleset/r%d.list}\n", i, origin.URL, i, i)
			}
			source.WriteString("rules:\n")
			for i := 0; i < count; i++ {
				fmt.Fprintf(&source, " - RULE-SET,r%d,DIRECT\n", i)
			}
			source.WriteString(" - MATCH,DIRECT\n")
			dataDir := filepath.Join(root, "data-"+scenario)
			if os.Mkdir(dataDir, 0700) != nil {
				t.Fatal("fresh empty data directory required")
			}
			a := &Application{baseDir: root, dataDir: dataDir}
			var downloadProcess *tunRuleBootstrapProcess
			starts := 0
			bundle, prepareErr := a.prepareTunResourcesWithBootstrap(ctx, []byte(source.String()), func(context.Context, string) ([]byte, error) {
				directAttempts.Add(1)
				return nil, errors.New("synthetic-injected-direct-failure")
			}, func(ctx context.Context, core string, content []byte) (tunRuleDownloadSession, error) {
				starts++
				process, err := startNativeTunRuleBootstrap(ctx, core, content)
				if err == nil {
					downloadProcess = process.(*tunRuleBootstrapProcess)
				}
				return process, err
			})
			if starts != 1 || directAttempts.Load() == 0 || downloadProcess == nil {
				t.Fatalf("native retry was not exercised: %v", prepareErr)
			}
			if processExists(downloadProcess.pid) || checkCoreListener(downloadProcess.port, downloadProcess.pid) == nil {
				t.Fatal("downloader process or listener survived preparation")
			}
			select {
			case <-downloadProcess.done:
			default:
				t.Fatal("preparation returned before downloader cleanup")
			}
			if entries, err := os.ReadDir(dataDir); err != nil || len(entries) != 0 {
				t.Fatal("resource preparation wrote to data directory")
			}
			switch scenario {
			case "complete-32":
				config, resources, err := unpackTunResourceBundle(bundle)
				if prepareErr != nil || err != nil || len(resources) != count || originCalls.Load() != int32(count) {
					t.Fatalf("complete synthetic subscription failed: %v", prepareErr)
				}
				if _, err := renderTunProfileResources(config, "MihomoLite-0123456789ab", resources); err != nil {
					t.Fatal("completed bundle failed final TUN projection")
				}
			case "http404":
				if prepareErr == nil || !strings.Contains(prepareErr.Error(), "HTTP 404") || strings.Contains(prepareErr.Error(), "synthetic-private") || len(bundle) != 0 || originCalls.Load() != 1 {
					t.Fatal("HTTP failure was lost or private response leaked")
				}
			case "cancel":
				if !errors.Is(prepareErr, errConnectionCancelled) || len(bundle) != 0 || originCalls.Load() != 1 {
					t.Fatal("native in-flight cancellation failed")
				}
			case "wrong-node-password":
				if prepareErr == nil || len(bundle) != 0 || originCalls.Load() != 0 {
					t.Fatal("failed Shadowsocks node was bypassed")
				}
			}
			report["scenarios"].(map[string]any)[scenario] = map[string]any{
				"passed": !t.Failed(), "resourceCount": count, "originCalls": originCalls.Load(),
				"injectedDirectAttempts": directAttempts.Load(), "bootstrapStarts": starts,
				"processCleanupConfirmed": true, "dataDirectoryUnchanged": true,
			}
		})
	}
}
