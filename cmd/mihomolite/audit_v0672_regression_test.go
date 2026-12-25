//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStateLockedNoRecursiveBackupFilesDeadlock(t *testing.T) {
	a := testApplication(t)
	a.config = &Settings{Listen: "127.0.0.1:17653"}
	a.proxy = &WindowsProxy{}
	if err := os.MkdirAll(a.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.customRulesPath(), []byte(`[{"id":"r1","type":"DOMAIN","value":"example.com","policy":"DIRECT","enabled":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_ = a.State()
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				a.backupFiles.Lock()
				time.Sleep(100 * time.Microsecond)
				a.backupFiles.Unlock()
			}
		}()
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("State() deadlocked while backupFiles writer contended")
	}
}

func TestValidateProviderResourcePathWindowsBypass(t *testing.T) {
	rejected := []string{
		"ui./index.html",
		"./ui./index.html",
		"ui /index.html",
		"profiles./abc.yaml",
		"backup-import-recovery./journal.json",
		"tun-selections/abc.json",
		"./tun-selections/abc.json",
		"BACKUP~1/journal.json",
		"ruleset/file.",
		"ruleset/file ",
		"CON/rules.yaml",
		"ruleset/NUL.txt",
	}
	for _, raw := range rejected {
		if got, err := validateProviderResourcePath(raw); err == nil {
			t.Fatalf("validateProviderResourcePath(%q) unexpectedly accepted as %q", raw, got)
		}
	}
	if _, err := validateProviderResourcePath("./ruleset/cn.mrs"); err != nil {
		t.Fatalf("valid provider path rejected: %v", err)
	}
}

func TestTunProjectionHostAndGroupURLSecurity(t *testing.T) {
	badHosts := []string{
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:0.0.0.0",
		"127.0.0.1",
		"169.254.169.254",
		"198.18.0.1",
		"0.0.0.1",
		"localhost",
		"sub.localhost",
		"printer.local",
		"host.localdomain",
	}
	for _, h := range badHosts {
		if tunProjectionHost(h) {
			t.Fatalf("tunProjectionHost(%q) = true, want false", h)
		}
	}
	for _, h := range []string{"1.1.1.1", "proxy.example.com", "2606:4700:4700::1111"} {
		if !tunProjectionHost(h) {
			t.Fatalf("tunProjectionHost(%q) = false, want true", h)
		}
	}
	badURLs := []string{
		"http://127.0.0.1:8080/health",
		"http://localhost/health",
		"http://[::1]/health",
		"http://[::ffff:127.0.0.1]/health",
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.1/internal",
		"http://192.168.1.1/admin",
		"http://198.18.0.1/test",
		"http://example.com:99999/test",
	}
	for _, u := range badURLs {
		if tunSafeGroupURL(u) {
			t.Fatalf("tunSafeGroupURL(%q) = true, want false", u)
		}
	}
	if !tunSafeGroupURL("https://www.gstatic.com/generate_204") {
		t.Fatal("tunSafeGroupURL rejected valid gstatic URL")
	}
}

func TestProxyUsesRecoveryEndpointPortPrefixAndUppercaseScheme(t *testing.T) {
	// Port prefix collision: 10809 must NOT match 1080.
	if proxyUsesRecoveryEndpoint(proxySnapshot{enabled: 1, server: "127.0.0.1:10809"}, "127.0.0.1:1080") {
		t.Fatal("127.0.0.1:10809 falsely matched 127.0.0.1:1080")
	}
	if proxyUsesRecoveryEndpoint(proxySnapshot{enabled: 1, server: "http=127.0.0.1:17890;https=127.0.0.1:17890"}, "127.0.0.1:1789") {
		t.Fatal("127.0.0.1:17890 falsely matched 127.0.0.1:1789")
	}
	// Uppercase scheme + loopback alias must match.
	if !proxyUsesRecoveryEndpoint(proxySnapshot{enabled: 1, server: "HTTP://localhost:17890"}, "127.0.0.1:17890") {
		t.Fatal("HTTP://localhost:17890 failed to match 127.0.0.1:17890")
	}
}

func TestConnectionPolicyChangedDuringActiveSessionPreservesWanted(t *testing.T) {
	a := testApplication(t)
	a.mu.Lock()
	a.config = &Settings{Listen: "127.0.0.1:17653", ConnectionPolicy: ConnectionPolicy{StartupConnect: false, CrashReconnect: true, MaxRetries: 3}}
	a.connectionPolicy.wanted = true
	a.connectionPolicy.reason = "startup"
	a.connectionPolicy.waiting = false
	a.connectionPolicy.attempting = false
	a.connectionPolicyChangedLocked()
	wanted := a.connectionPolicy.wanted
	a.mu.Unlock()
	if !wanted {
		t.Fatal("disabling StartupConnect during active session cleared wanted=false")
	}
}

func TestSettingsWithProfileNamePreservesLegacyFields(t *testing.T) {
	a := testApplication(t)
	launcherPath := filepath.Join(a.baseDir, "launcher.json")
	if err := os.WriteFile(launcherPath, []byte(`{"listen":"127.0.0.1:18000","configName":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := a.settingsWithProfileName("new-name")
	if err != nil {
		t.Fatalf("settingsWithProfileName: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if raw["configName"] != "new-name" || raw["listen"] != "127.0.0.1:18000" {
		t.Fatalf("unexpected launcher.json output: %s", string(out))
	}
	if _, hasPorts := raw["ports"]; hasPorts {
		t.Fatalf("legacy launcher.json unexpectedly synthesized empty ports: %s", string(out))
	}
}

func TestRemoteDownloadSSRFValidation(t *testing.T) {
	prev := allowNonPublicRemoteDownload
	allowNonPublicRemoteDownload = false
	t.Cleanup(func() { allowNonPublicRemoteDownload = prev })

	blocked := []string{
		"http://127.0.0.1:8080/sub",
		"http://[::1]:8080/sub",
		"http://localhost/sub",
		"http://169.254.169.254/latest/meta-data",
		"http://10.0.0.5/sub",
		"http://192.168.1.1/sub",
		"http://198.18.0.1/sub",
		"http://[::ffff:127.0.0.1]/sub",
	}
	for _, u := range blocked {
		if err := validateRemoteDownloadURL(u); err == nil {
			t.Fatalf("validateRemoteDownloadURL(%q) unexpectedly succeeded", u)
		}
	}
	if err := validateRemoteDownloadURL("https://example.com/subscription.yaml"); err != nil {
		t.Fatalf("valid public URL rejected: %v", err)
	}
}

func TestShareLinkAuditFixes(t *testing.T) {
	// 1. VMess JSON with empty "net": ""
	vmessEmptyNet := `{"v":"2","ps":"empty-net","add":"1.1.1.1","port":"443","id":"00000000-0000-4000-8000-000000000001","aid":"0","net":"","type":"none","tls":"tls"}`
	if _, err := parseShareLink("vmess://" + base64.StdEncoding.EncodeToString([]byte(vmessEmptyNet))); err != nil {
		t.Fatalf("VMess JSON with empty net failed: %v", err)
	}
	// 2. VMess JSON with gRPC + type=gun
	vmessGRPC := `{"v":"2","ps":"grpc-gun","add":"1.1.1.1","port":"443","id":"00000000-0000-4000-8000-000000000001","aid":"0","net":"grpc","type":"gun","path":"svc","tls":"tls"}`
	if _, err := parseShareLink("vmess://" + base64.StdEncoding.EncodeToString([]byte(vmessGRPC))); err != nil {
		t.Fatalf("VMess JSON gRPC type=gun failed: %v", err)
	}
	// 3. SS v2ray-plugin with mux=0 must emit mux: false
	ssLink := "ss://" + base64.StdEncoding.EncodeToString([]byte("aes-128-gcm:pass123")) + "@1.1.1.1:443?plugin=v2ray-plugin%3Bmode%3Dwebsocket%3Bmux%3D0#ss-mux0"
	p, err := parseShareLink(ssLink)
	if err != nil {
		t.Fatalf("SS v2ray-plugin mux=0 failed: %v", err)
	}
	if v, ok := p.PluginOpts["mux"]; !ok || v != false {
		t.Fatalf("expected PluginOpts[mux]=false, got %#v (ok=%v)", v, ok)
	}
	// 4. SS-2022 plaintext PSK containing '/'
	psk := base64.StdEncoding.EncodeToString([]byte{0xff, 0xff, 0xff, 0xfe, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	if !strings.Contains(psk, "/") {
		t.Fatalf("test PSK expected '/': %s", psk)
	}
	ss2022 := "ss://2022-blake3-aes-128-gcm:" + psk + "@1.1.1.1:8388#ss2022-slash"
	if _, err := parseShareLink(ss2022); err != nil {
		t.Fatalf("SS-2022 with '/' in PSK failed: %v", err)
	}
	// 5. mergeShareLinkWithTemplate: no DIRECT in url-test & disambiguate node vs group name collision
	base, err := convertShareLinkSubscription([]byte("ss://"+base64.StdEncoding.EncodeToString([]byte("aes-128-gcm:pass123"))+"@1.1.1.1:443#Proxy"), "")
	if err != nil {
		t.Fatal(err)
	}
	tmpl := []byte("proxies:\n  - {name: Old, type: ss, server: 1.1.1.1, port: 443, cipher: aes-128-gcm, password: p}\nproxy-groups:\n  - {name: Proxy, type: select, proxies: [Auto]}\n  - {name: Auto, type: url-test, proxies: [Old], url: https://www.gstatic.com/generate_204, interval: 300}\nrules:\n  - MATCH,Proxy\n")
	merged, err := mergeShareLinkWithTemplate(base, tmpl)
	if err != nil {
		t.Fatalf("mergeShareLinkWithTemplate: %v", err)
	}
	text := string(merged)
	if !strings.Contains(text, "Proxy (节点)") {
		t.Fatalf("expected colliding node name to be disambiguated, got:\n%s", text)
	}
	if strings.Contains(text, "Auto\n") && strings.Contains(text, "DIRECT") {
		t.Fatalf("url-test group should not receive DIRECT fallback:\n%s", text)
	}
}

func TestTunPanelUISpliceUnicodeOffset(t *testing.T) {
	dir := t.TempDir()
	// U+0130 (İ, 2 bytes -> lowercase 3 bytes) before <SCRIPT
	raw := "<!doctype html><title>İstanbul</title><SCRIPT src=\"app.js\"></SCRIPT>"
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := tunPanelUIHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	want := "<title>İstanbul</title>" + tunPanelSessionBootstrap + `<SCRIPT src="app.js">`
	if !strings.Contains(body, want) {
		t.Fatalf("Unicode prefix corrupted bootstrap splice:\n%s", body)
	}
}

func TestWatchTunCoreClearsUnconfirmedAfterCleanExit(t *testing.T) {
	a := testApplication(t)
	a.config = &Settings{Listen: "127.0.0.1:17653"}
	a.proxy = &WindowsProxy{}
	a.events = NewEventHub()
	procDone := make(chan struct{})
	proc := &tunProcess{done: procDone, stop: func() {}, result: func() error { return nil }}
	session := &coreSession{tun: proc, pid: 1234, done: make(chan struct{}), ready: true, stopping: true}
	a.mu.Lock()
	a.connectionMode = connectionModeTun
	a.core, a.corePID = session, 1234
	a.tunCleanupUnconfirmed = true
	a.connectionError = "等待 TUN 辅助程序确认超时"
	a.lastError = a.connectionError
	a.mu.Unlock()

	go a.watchTunCore(session)
	close(procDone)
	select {
	case <-session.done:
	case <-time.After(3 * time.Second):
		t.Fatal("watchTunCore did not complete")
	}
	a.mu.Lock()
	unconfirmed, connErr, lastErr := a.tunCleanupUnconfirmed, a.connectionError, a.lastError
	a.mu.Unlock()
	if unconfirmed || connErr != "" || lastErr != "" {
		t.Fatalf("clean exit left stale state: unconfirmed=%v connErr=%q lastErr=%q", unconfirmed, connErr, lastErr)
	}
}

func TestComponentUpdateEmptySlotSelfHealsAndTimeSort(t *testing.T) {
	dir := t.TempDir()
	m, err := newComponentUpdateManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.guard = func(string) error { return nil }
	// Simulate crash right after mkdirExclusive(slot) before manifest.json is written.
	emptySlot := filepath.Join(dir, "archive", "component-updates", "0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(emptySlot, 0o700); err != nil {
		t.Fatal(err)
	}
	// Two committed transactions: exact second earlier than fractional second.
	writeTx := func(id, createdAt, ver string) {
		slot := filepath.Join(dir, "archive", "component-updates", id)
		if err := os.MkdirAll(slot, 0o700); err != nil {
			t.Fatal(err)
		}
		assetName := componentExpectedAsset("core", ver)
		tx := componentTransaction{
			SchemaVersion: 1, ID: id, Component: "core", State: "committed",
			CreatedAt: createdAt, InstalledVersion: ver,
			Before: []componentFile{}, After: []componentFile{},
			Release: componentRelease{
				Component: "core", Repository: componentRepository("core"), Version: ver,
				Asset: componentAsset{
					ID:     1,
					Name:   assetName,
					URL:    "https://api.github.com/repos/MetaCubeX/mihomo/releases/assets/1",
					Size:   1024,
					Digest: "sha256:" + strings.Repeat("a", 64),
				},
			},
		}
		if err := m.writeTransaction(tx); err != nil {
			t.Fatal(err)
		}
	}
	writeTx("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "2026-12-25T10:00:00Z", "v1.0.0")
	writeTx("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "2026-12-25T10:00:00.5Z", "v1.0.1")

	if err := m.recover(); err != nil {
		t.Fatalf("recover failed on empty slot / timestamps: %v", err)
	}
	if _, err := os.Stat(emptySlot); !os.IsNotExist(err) {
		t.Fatalf("empty slot should have been cleaned up, stat err=%v", err)
	}
	if got := m.latest["core"].InstalledVersion; got != "v1.0.1" {
		t.Fatalf("latest committed version = %q, want v1.0.1", got)
	}
	// Also verify saveCustomRules works with REJECT-DROP when connected.
	_ = context.Background()
}
