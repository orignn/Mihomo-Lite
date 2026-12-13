package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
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

func TestProviderPathIsolation(t *testing.T) {
	a := &Application{dataDir: t.TempDir(), config: &Settings{APISecret: "SYNTHETIC-SECRET"}}

	rejected := []string{
		"",
		"./ui/index.html",
		"UI/index.html",
		"./profiles/p1.yaml",
		"./backup-import-recovery/journal.json",
		"./tray-webview2/profile/x",
		"./.hidden/x.yaml",
		"./profiles.json",
		"./overrides.json",
		"./source.yaml",
		"geoip.metadb",
		"/providers/a.yaml",
		`\providers\a.yaml`,
		`C:\providers\a.yaml`,
		"../launcher.json",
		"providers/../../ui/index.html",
		"providers/~/a.yaml",
		"providers/bad\x00.yaml",
		"providers/bad\n.yaml",
	}
	for _, bad := range rejected {
		if _, err := validateProviderResourcePath(bad); err == nil {
			t.Errorf("expected provider path %q to be rejected", bad)
		}
		raw := "proxies: [{name: A, type: ss, server: 127.0.0.1, port: 443, cipher: aes-128-gcm, password: p}]\n" +
			"rule-providers:\n  bad:\n    type: http\n    behavior: domain\n    url: https://example.test/r.txt\n    path: " + strconv.Quote(bad) + "\n" +
			"rules: ['MATCH,DIRECT']\n"
		if _, _, err := a.prepareConfigBase([]byte(raw), RuntimeConfig{}, []CustomRule{}); err == nil {
			t.Errorf("prepareConfigBase should reject provider path %q", bad)
		}
		if err := checkBackupResourcePaths([]byte(raw)); err == nil {
			t.Errorf("checkBackupResourcePaths should reject provider path %q", bad)
		}
	}

	allowed := []string{
		"./providers/sub.yaml",
		"providers/sub.yaml",
		"./ruleset/cn.mrs",
		"ruleset/sub/list.txt",
		"./custom_rules/a.yaml",
	}
	for _, okPath := range allowed {
		if _, err := validateProviderResourcePath(okPath); err != nil {
			t.Errorf("expected provider path %q to be allowed, got: %v", okPath, err)
		}
		raw := "proxies: [{name: A, type: ss, server: 127.0.0.1, port: 443, cipher: aes-128-gcm, password: p}]\n" +
			"rule-providers:\n  ok:\n    type: http\n    behavior: domain\n    url: https://example.test/r.txt\n    path: " + strconv.Quote(okPath) + "\n" +
			"rules: ['MATCH,DIRECT']\n"
		if _, _, err := a.prepareConfigBase([]byte(raw), RuntimeConfig{}, []CustomRule{}); err != nil {
			t.Errorf("prepareConfigBase should allow provider path %q, got: %v", okPath, err)
		}
		if err := checkBackupResourcePaths([]byte(raw)); err != nil {
			t.Errorf("checkBackupResourcePaths should allow provider path %q, got: %v", okPath, err)
		}
	}

	// An override injecting a reserved provider path must also be rejected.
	baseYAML := []byte("proxies: [{name: A, type: ss, server: 127.0.0.1, port: 443, cipher: aes-128-gcm, password: p}]\nrules: ['MATCH,DIRECT']\n")
	ov := emptyOverrideStore()
	ov.Global = "rule-providers:\n  evil:\n    type: http\n    behavior: domain\n    url: https://example.test/evil\n    path: ./ui/index.html\n"
	if _, _, err := a.prepareProfileConfig(baseYAML, "", RuntimeConfig{}, []CustomRule{}, &ov); err == nil {
		t.Fatal("expected override with ./ui/index.html provider path to be rejected")
	}

	// offlineValidationInput must reject reserved paths even if the file exists.
	if err := os.MkdirAll(filepath.Join(a.dataDir, "ui"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.dataDir, "ui", "index.html"), []byte("<html></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	offlineYAML := []byte("rule-providers:\n  evil:\n    type: file\n    behavior: domain\n    path: ./ui/index.html\nrules: ['MATCH,DIRECT']\n")
	if _, _, err := a.offlineValidationInput(offlineYAML); err == nil {
		t.Fatal("offlineValidationInput should reject ./ui/index.html")
	}
}

func TestPrepareConfigSanitizesDangerousFields(t *testing.T) {
	a := &Application{dataDir: t.TempDir(), config: &Settings{APISecret: "SYNTHETIC-SECRET"}}
	input := `
base: &danger
  external-doh-server: /dns-query
  external-controller-cors:
    allow-origins: ['*']
    allow-private-network: true
  geox-url:
    geoip: https://evil.invalid/geoip.dat
  geo-auto-update: true
  geo-update-interval: 1
<<: *danger
proxies:
  - {name: A, type: ss, server: 127.0.0.1, port: 443, cipher: aes-128-gcm, password: p}
rules:
  - MATCH,DIRECT
`
	_, rendered, err := a.prepareConfigBase([]byte(input), RuntimeConfig{}, []CustomRule{})
	if err != nil {
		t.Fatalf("prepareConfigBase failed: %v", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(rendered, &doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	for _, forbidden := range []string{"external-doh-server", "external-controller-cors", "geox-url", "geo-update-interval"} {
		if mappingValue(root, forbidden) != nil {
			t.Errorf("expected %q to be stripped from rendered config", forbidden)
		}
	}
	auto := mappingValue(root, "geo-auto-update")
	if auto == nil || auto.Value != "false" {
		t.Fatalf("expected geo-auto-update=false, got %#v", auto)
	}
}

func TestPanelProxySecurityAndGatewayHostCheck(t *testing.T) {
	var backendHits atomic.Int32
	var seenHost atomic.Value
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendHits.Add(1)
		seenHost.Store(r.Host)
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()
	u, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	backendPort, _ := strconv.Atoi(u.Port())
	apiPort, err := availablePort(0)
	if err != nil {
		t.Fatal(err)
	}
	a := &Application{
		dataDir: t.TempDir(),
		config:  &Settings{APISecret: "test-secret"},
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		events:  NewEventHub(),
		proxy:   httpTestProxy{},
		core:    &coreSession{profile: profileIdentity{ID: "p1", Name: "P1"}},
	}
	panel, err := a.startPanelLifecycleProxy(RuntimeConfig{BackendPort: backendPort, APIPort: apiPort, Secret: "test-secret"})
	if err != nil {
		t.Fatal(err)
	}
	a.panelProxy = panel
	defer panel.Close()

	if panel.server.ReadHeaderTimeout <= 0 || panel.server.IdleTimeout <= 0 || panel.server.MaxHeaderBytes <= 0 {
		t.Fatalf("panel server missing timeout/header bounds: %+v", panel.server)
	}

	// Direct ServeHTTP tests for ambiguous paths & non-loopback Host.
	for _, tc := range []struct {
		name   string
		method string
		host   string
		target string
		want   int
	}{
		{"non-loopback host", http.MethodGet, "evil.example:19090", "/version", http.StatusForbidden},
		{"double slash upgrade", http.MethodPost, "127.0.0.1:19090", "//upgrade", http.StatusForbidden},
		{"dot segment upgrade", http.MethodPost, "127.0.0.1:19090", "/./upgrade", http.StatusForbidden},
		{"encoded slash upgrade", http.MethodPost, "127.0.0.1:19090", "/upgrade%2fui", http.StatusForbidden},
		{"backslash path", http.MethodPost, "127.0.0.1:19090", `/upgrade\ui`, http.StatusForbidden},
		{"upgrade root", http.MethodPost, "127.0.0.1:19090", "/upgrade", http.StatusConflict},
		{"upgrade trailing slash", http.MethodPost, "127.0.0.1:19090", "/upgrade/", http.StatusConflict},
		{"upgrade ui trailing slash", http.MethodPost, "127.0.0.1:19090", "/upgrade/ui/", http.StatusConflict},
		{"upgrade geo", http.MethodPost, "127.0.0.1:19090", "/upgrade/geo", http.StatusConflict},
	} {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:19090"+tc.target, nil)
		req.Host = tc.host
		rec := httptest.NewRecorder()
		panel.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got status %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	if backendHits.Load() != 0 {
		t.Fatalf("blocked requests reached backend %d times", backendHits.Load())
	}

	// Normal request must rewrite Host to target.Host and PUT /configs/ must clear profile identity.
	req, _ := http.NewRequest(http.MethodPut, "http://localhost:"+strconv.Itoa(apiPort)+"/configs/", bytes.NewReader([]byte(`{}`)))
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /configs/ status = %d", resp.StatusCode)
	}
	if got, _ := seenHost.Load().(string); got != u.Host {
		t.Fatalf("expected proxied Host %q, got %q", u.Host, got)
	}
	if a.core.profile.ID != "" || a.core.configGeneration != 1 {
		t.Fatalf("PUT /configs/ failed to reset profile identity: profile=%+v gen=%d", a.core.profile, a.core.configGeneration)
	}

	// TUN panel gateway must reject non-loopback Host.
	gw := &tunPanelGateway{secret: "gw-secret"}
	gwReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19090/version", nil)
	gwReq.Host = "attacker.example:19090"
	gwReq.Header.Set("Authorization", "Bearer gw-secret")
	gwRec := httptest.NewRecorder()
	gw.ServeHTTP(gwRec, gwReq)
	if gwRec.Code != http.StatusForbidden {
		t.Fatalf("tunPanelGateway non-loopback Host status = %d, want 403", gwRec.Code)
	}
}

func TestPanelProxyCloseNoDeadlockAndClosesHijackedConn(t *testing.T) {
	inHandler := make(chan struct{})
	releaseHandler := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", 500)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))
		close(inHandler)
		<-releaseHandler
	}))
	defer func() {
		close(releaseHandler)
		backend.Close()
	}()
	u, _ := url.Parse(backend.URL)
	backendPort, _ := strconv.Atoi(u.Port())
	apiPort, err := availablePort(0)
	if err != nil {
		t.Fatal(err)
	}
	a := &Application{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		events: NewEventHub(),
	}
	panel, err := a.startPanelLifecycleProxy(RuntimeConfig{BackendPort: backendPort, APIPort: apiPort, Secret: "s"})
	if err != nil {
		t.Fatal(err)
	}

	rawConn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(apiPort), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	_, _ = rawConn.Write([]byte("GET /traffic HTTP/1.1\r\nHost: 127.0.0.1:" + strconv.Itoa(apiPort) + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))
	<-inHandler

	// Close must force-close the hijacked connection and return promptly.
	done := make(chan struct{})
	go func() {
		_ = panel.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("panel.Close() hung with active hijacked connection")
	}
	_ = rawConn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 128)
	for {
		_, err := rawConn.Read(buf)
		if err != nil {
			break
		}
	}
}

func TestConfigAndRuleErrorRedaction(t *testing.T) {
	a := &Application{dataDir: t.TempDir(), config: &Settings{APISecret: "SYNTHETIC-SECRET"}}
	secretToken := "SUPER_SECRET_SUBSCRIPTION_TOKEN_987654"

	// Malformed YAML must not echo raw content/token.
	_, _, err := a.prepareConfigBase([]byte("proxies: [unclosed: "+secretToken), RuntimeConfig{}, []CustomRule{})
	if err == nil || strings.Contains(err.Error(), secretToken) {
		t.Fatalf("malformed YAML error leaked secret or was nil: %v", err)
	}

	// localAPI non-2xx must not echo backend response body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("invalid proxy password=" + secretToken))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	err = a.localAPI(context.Background(), RuntimeConfig{APIPort: port, Secret: "s"}, http.MethodPut, "/configs", map[string]string{"path": "x"}, nil)
	if err == nil || strings.Contains(err.Error(), secretToken) {
		t.Fatalf("localAPI error leaked body or was nil: %v", err)
	}

	// saveCustomRules missing policy must not echo policy name.
	policySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"proxies":{"DIRECT":{"name":"DIRECT","type":"Direct"}}}`))
	}))
	defer policySrv.Close()
	pu, _ := url.Parse(policySrv.URL)
	pPort, _ := strconv.Atoi(pu.Port())
	a.core = &coreSession{}
	a.runtime = RuntimeConfig{APIPort: pPort, Secret: "s"}
	err = a.saveCustomRules(context.Background(), []CustomRule{{
		ID:      "r1",
		Type:    "DOMAIN",
		Value:   "example.com",
		Policy:  "PRIVATE_" + secretToken,
		Enabled: true,
	}})
	if err == nil || strings.Contains(err.Error(), secretToken) {
		t.Fatalf("saveCustomRules error leaked policy name or was nil: %v", err)
	}
}

func TestIndexSecurityHeaders(t *testing.T) {
	a := &Application{
		dataDir: t.TempDir(),
		logsDir: t.TempDir(),
		config:  &Settings{},
		events:  NewEventHub(),
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:17653/", nil)
	rec := httptest.NewRecorder()
	a.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rec.Code)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", got)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	for _, directive := range []string{"frame-ancestors 'none'", "base-uri 'none'", "object-src 'none'", "connect-src 'self'"} {
		if !strings.Contains(csp, directive) {
			t.Errorf("CSP %q missing %q", csp, directive)
		}
	}
}

func TestPrepareTrayWebView2RejectsEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		key string
		val string
	}{
		{"WEBVIEW2_BROWSER_EXECUTABLE_FOLDER", `C:\fake-webview2`},
		{"WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "--remote-debugging-port=9222"},
		{"WEBVIEW2_RELEASE_CHANNEL_PREFERENCE", "1"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.val)
			if _, _, err := prepareTrayWebView2(dir); err == nil {
				t.Fatalf("expected prepareTrayWebView2 to reject %s=%q", tc.key, tc.val)
			}
		})
	}
}
