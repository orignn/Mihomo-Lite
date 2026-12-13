//go:build windows

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const opt005007008BrowserGate = "MIHOMOLITE_TEST_OPT005007008_BROWSER"
const opt039ReferenceSHA256 = "5db2a7e1f559b96b5e8ff2cbe4179541b05818d56f7fafda513af9baad49c5dd"

type optBrowserTransport struct{ calls atomic.Uint32 }

func (tr *optBrowserTransport) RoundTrip(*http.Request) (*http.Response, error) {
	tr.calls.Add(1)
	return nil, errors.New("component network forbidden in isolated browser fixture")
}

// Real Edge, embedded indexUI and local APIs. Validation is a shape-only test
// runner (-t only), not the official core. Component GET hashes synthetic local
// files; check/download responses and progress are SIMULATED, never a real
// update. No startup worker, connect, registry, proxy, install or rollback runs.
func TestOPT005007008Browser(t *testing.T) {
	sessionOnly := os.Getenv("MIHOMOLITE_TEST_SESSION_LOG_BROWSER") == "1"
	focused := os.Getenv("MIHOMOLITE_TEST_FOCUSED_ACCEPTANCE") == "1" || sessionOnly
	if os.Getenv(opt005007008BrowserGate) != "1" && !focused {
		t.Skip("requires explicit isolated OPT-005/007/008 Edge gate")
	}
	t.Setenv(draftBrowserGate, "1")
	root := draftTestWorkspace(t)
	// Exact approved preview bytes: read-only, local and nonce-authenticated.
	referencePath := filepath.Join(root, "tests", "fixtures", "home-preview-opt039.html")
	referenceHTML, err := os.ReadFile(referencePath)
	if err != nil {
		t.Fatal(err)
	}
	referenceHash := sha256.Sum256(referenceHTML)
	if hex.EncodeToString(referenceHash[:]) != opt039ReferenceSHA256 {
		t.Fatalf("approved visual reference SHA-256 changed: %x", referenceHash)
	}
	t.Logf("approved homepage reference SHA-256: %x", referenceHash)
	base := filepath.Join(root, ".cache", "tests", "ui-mica", "browser")
	if focused {
		base = filepath.Join(root, ".cache", "tests", "opt025-027", "edge-acceptance")
	}
	if sessionOnly {
		base = filepath.Join(root, ".cache", "tests", "opt-043", "edge-acceptance")
	}
	if err := checkBackupPath(base); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := checkBackupPath(base); err != nil {
		t.Fatal(err)
	}
	runDir, err := os.MkdirTemp(base, time.Now().UTC().Format("20060102T150405Z")+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("isolated OPT-005/007/008/025/026/027 Edge evidence: %s", runDir)
	uiHash := sha256.Sum256([]byte(indexHTML))
	t.Logf("embedded UI SHA-256: %x; shape-only validator; component network responses simulated; no installs", uiHash)
	tmp := filepath.Join(runDir, "tmp")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", tmp)
	t.Setenv("TMP", tmp)
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := server.Listener.Addr().String()
	if !strings.HasPrefix(address, "127.0.0.1:") || strings.HasSuffix(address, ":17653") {
		t.Fatal("fixture requires a private ephemeral IPv4 listener")
	}
	fixture := draftBrowserFixture{
		URL: "http://" + address, Token: hex.EncodeToString(nonce[:]), Version: AppVersion, Edge: findDraftBrowserEdge(t),
		Profiles: []draftBrowserProfile{
			{ID: strings.Repeat("a", 64), Name: "Synthetic Alpha", YAML: draftBrowserYAML("Alpha") + "secret: synthetic-source-secret\n"},
			{ID: strings.Repeat("b", 64), Name: "Synthetic Beta", YAML: draftBrowserYAML("Beta")},
		},
		Rule: CustomRule{ID: "opt005007008-seed", Type: "DOMAIN", Value: "synthetic.browser-fixture.invalid", Policy: "DIRECT", Enabled: true},
	}
	app := seedDraftBrowserApplication(t, runDir, fixture)
	app.config.Listen = address
	app.config.Ports.Web = PortOption{Mode: "fixed", Port: server.Listener.Addr().(*net.TCPAddr).Port}
	if err := app.saveSettingsValue(*app.config); err != nil {
		t.Fatal(err)
	}
	app.runtime.Secret = fixture.Token
	app.logs = newSessionLogSet(app.logsDir)
	logWriter, launcherSession, err := app.logs.launcherWriter()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.logs.stop(launcherSession) })
	if err := writeLogHeader(logWriter, "Launcher", time.Now()); err != nil {
		t.Fatal(err)
	}
	app.logger = slog.New(multiHandler{handlers: []slog.Handler{app.logStore, newPrettyFileHandler(logWriter, nil)}})
	var logFixtureMu sync.Mutex
	coreSession, err := app.logs.start("mihomo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.logs.stop(coreSession) })
	if _, err := coreSession.current.Write([]byte("synthetic core fixture\n")); err != nil {
		t.Fatal(err)
	}
	installDraftBrowserValidator(t, app.baseDir)
	// Launcher and panel identity are derived from these exclusively synthetic
	// files, not the daily launcher, its CURRENT/release manifest, or its panel.
	launcherBytes := []byte("Synthetic OPT-008 launcher identity; not executable.\n")
	for path, data := range map[string][]byte{
		filepath.Join(app.baseDir, "MihomoLite.exe"):   launcherBytes,
		filepath.Join(app.dataDir, "ui", "index.html"): []byte("<!doctype html><title>Synthetic component fixture</title>"),
	} {
		if err := atomicWrite(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// No CURRENT/release manifest: this is deliberately an unmanaged fixture,
	// so a simulated prepared download can expose confirmation without
	// relaxing the real controlled-publication installation policy.
	manager, err := newComponentUpdateManager(app.baseDir)
	if err != nil {
		t.Fatal(err)
	}
	transport := &optBrowserTransport{}
	manager.client = &http.Client{Transport: transport}
	// The fixture has no core process. Do not inspect machine-wide processes.
	manager.guard = func(string) error { return nil }
	app.componentUpdates = manager
	var mocks, installs, forbidden, formRequests, policySaves atomic.Uint32
	var settingsFailure, importFailure atomic.Bool
	logFailure := map[string]*atomic.Bool{"launcher": {}, "core": {}}
	profileFailures := map[string]*atomic.Bool{"edit": {}, "delete": {}, "switch": {}}
	immutable := map[string][32]byte{}
	for _, path := range []string{
		referencePath,
		app.profileContentPath(fixture.Profiles[0].ID), app.profileContentPath(fixture.Profiles[1].ID),
		filepath.Join(app.dataDir, "source.yaml"), filepath.Join(app.baseDir, "runtime", coreExecutable),
		filepath.Join(app.baseDir, "MihomoLite.exe"), filepath.Join(app.dataDir, "ui", "index.html"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		immutable[path] = sha256.Sum256(data)
	}
	routes := app.Routes()
	server.Config.ReadHeaderTimeout = 5 * time.Second
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != address || r.Header.Get(draftBrowserFixtureHeader) != fixture.Token {
			writeJSON(w, http.StatusForbidden, errorResponse{Error: "private fixture required"})
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /__opt_fixture_home_reference":
			if r.URL.RawQuery != "" {
				forbidden.Add(1)
				writeJSON(w, 403, errorResponse{Error: "reference fixture accepts no query"})
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
			_, _ = w.Write(referenceHTML)
			return
		case "GET /__opt_fixture_metrics":
			_, runtimeErr := os.Stat(filepath.Join(app.dataDir, "runtime.yaml"))
			sourceUnchanged := true
			for path, want := range immutable {
				data, err := os.ReadFile(path)
				if err != nil || sha256.Sum256(data) != want {
					sourceUnchanged = false
				}
			}
			writeJSON(w, 200, map[string]any{"mockComponentRequests": mocks.Load(), "installRequests": installs.Load(), "forbiddenRequests": forbidden.Load(), "networkRequests": transport.calls.Load(), "runtimeFileAbsent": errors.Is(runtimeErr, os.ErrNotExist), "syntheticOnly": true, "sourceUnchanged": sourceUnchanged, "formRequests": formRequests.Load(), "policySaves": policySaves.Load()})
			return
		case "POST /__opt_fixture_subscription_seed":
			// Preserve the older two-local-profile compact-home fixture. Seed only
			// after that acceptance; this edits synthetic metadata, never downloads.
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
			var input json.RawMessage
			if err != nil || json.Unmarshal(body, &input) != nil || string(input) != "{}" || r.URL.RawQuery != "" {
				forbidden.Add(1)
				writeJSON(w, 403, errorResponse{Error: "metadata seed accepts only an empty object"})
				return
			}
			store, err := app.loadProfileStore()
			if err != nil || len(store.Profiles) != 2 || store.Profiles[0].ID != fixture.Profiles[0].ID || store.Profiles[0].Source != "local" {
				writeJSON(w, 409, errorResponse{Error: "synthetic subscription already seeded or invalid"})
				return
			}
			store.Profiles[0].Source = "subscription"
			store.Profiles[0].URL = "https://example.invalid/opt020-synthetic-subscription"
			// Existing non-default metadata, not a download; no scheduler runs.
			store.Profiles[0].UpdatePolicy = &subscriptionUpdatePolicy{
				Mode: "direct", UserAgent: "Synthetic-OPT020/1.0", Conditional: false, FailureBackoff: false,
			}
			if err := app.saveProfileStore(store); err != nil {
				writeJSON(w, 500, errorResponse{Error: "cannot seed synthetic subscription metadata"})
				return
			}
			writeJSON(w, 200, map[string]bool{"syntheticMetadataOnly": true, "downloaded": false})
			return
		case "POST /__opt_fixture_settings_failure_once":
			settingsFailure.Store(true)
			writeJSON(w, 200, map[string]bool{"simulatedFailure": true})
			return
		case "POST /__opt_fixture_log_session":
			logFixtureMu.Lock()
			defer logFixtureMu.Unlock()
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
			var input struct { Action string `json:"action"` }
			if err != nil || json.Unmarshal(body, &input) != nil || (input.Action != "stop" && input.Action != "start") {
				forbidden.Add(1)
				writeJSON(w, 403, errorResponse{Error: "invalid synthetic log lifecycle"})
				return
			}
			app.logs.stop(coreSession)
			if input.Action == "start" {
				coreSession, err = app.logs.start("mihomo")
				if err != nil { writeJSON(w, 500, errorResponse{Error: "cannot start isolated log session"}); return }
			}
			writeJSON(w, 200, map[string]string{"file": filepath.Base(coreSession.path)})
			return
		case "POST /__opt_fixture_log":
			logFixtureMu.Lock()
			defer logFixtureMu.Unlock()
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
			var input struct {
				Kind    string `json:"kind"`
				Message string `json:"message"`
				Fail    *bool  `json:"fail"`
			}
			if err != nil || json.Unmarshal(body, &input) != nil || logFailure[input.Kind] == nil || (input.Message != "" && input.Fail != nil) || (input.Message == "" && input.Fail == nil) || len(input.Message) > 256 {
				forbidden.Add(1)
				writeJSON(w, 403, errorResponse{Error: "invalid synthetic log fixture"})
				return
			}
			if input.Fail != nil {
				logFailure[input.Kind].Store(*input.Fail)
				writeJSON(w, 200, map[string]any{"kind": input.Kind, "simulatedFailure": *input.Fail})
				return
			}
			// A private memory-backed launcher entry is created through the real
			// logger; core text lives only in this isolated directory. Neither
			// the daily logs nor a real core process is touched.
			if input.Kind == "launcher" {
				app.logger.Info(input.Message)
			} else if _, err := coreSession.current.Write([]byte(input.Message + "\n")); err != nil {
				writeJSON(w, 500, errorResponse{Error: "cannot write isolated core log"})
				return
			}
			writeJSON(w, 200, map[string]string{"kind": input.Kind, "message": input.Message})
			return
		case "GET /api/logs", "GET /api/core-logs":
			kind := "launcher"
			if r.URL.Path == "/api/core-logs" {
				kind = "core"
			}
			if logFailure[kind].Load() {
				writeJSON(w, 503, errorResponse{Error: "Synthetic " + kind + " log read failure"})
				return
			}
		case "GET /api/settings":
			// Never call the real GET handler: it syncs Windows auto-start registry.
			writeJSON(w, 200, app.RuntimeSettings())
			return
		case "PUT /api/settings":
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
			var obj map[string]json.RawMessage
			if err != nil || json.Unmarshal(body, &obj) != nil || len(obj) != 1 || obj["connectionPolicy"] == nil {
				forbidden.Add(1)
				writeJSON(w, 403, errorResponse{Error: "fixture accepts only connectionPolicy; registry changes forbidden"})
				return
			}
			if settingsFailure.Swap(false) {
				writeJSON(w, 503, errorResponse{Error: "Synthetic settings save failure; input must remain"})
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		case "POST /__opt_fixture_profile_failure_once":
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
			var input struct {
				Action string `json:"action"`
			}
			if err != nil || json.Unmarshal(body, &input) != nil || !map[string]bool{"import": true, "edit": true, "delete": true, "switch": true}[input.Action] {
				forbidden.Add(1)
				writeJSON(w, 403, errorResponse{Error: "invalid synthetic profile failure action"})
				return
			}
			if input.Action == "import" {
				importFailure.Store(true)
			} else {
				profileFailures[input.Action].Store(true)
			}
			writeJSON(w, 200, map[string]any{"simulatedFailure": true, "action": input.Action})
			return
		case "POST /api/overrides/form":
			// The real conversion route is pure: no profile writes or runtime/core.
			formRequests.Add(1)
		case "POST /api/import":
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
			var input struct {
				Content string `json:"content"`
			}
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			if err != nil || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || r.URL.RawQuery != "" || input.Content == "" {
				forbidden.Add(1)
				writeJSON(w, 403, errorResponse{Error: "fixture allows only nonempty synthetic local YAML import"})
				return
			}
			if importFailure.Swap(false) {
				writeJSON(w, 503, errorResponse{Error: "Synthetic profile import failure; saved data must remain"})
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		case "POST /api/profiles":
			// Only local synthetic edits/deletes/switches and the existing
			// synthetic subscription policy save are enabled. No network operation.
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
			var input struct {
				Action  string                    `json:"action"`
				ID      string                    `json:"id"`
				Name    string                    `json:"name"`
				Mode    string                    `json:"mode"`
				Content string                    `json:"content"`
				Policy  *subscriptionUpdatePolicy `json:"policy"`
			}
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			decodeErr := decoder.Decode(&input)
			allowed := (input.Action == "edit" && input.ID != "" && input.Content != "" || (input.Action == "delete" || input.Action == "switch") && input.ID != "") && input.Name == "" && input.Mode == "" && input.Policy == nil
			if input.Action != "edit" && input.Content != "" {
				allowed = false
			}
			if input.Action == "update-policy" {
				allowed = input.ID == fixture.Profiles[0].ID && input.Name == "" && input.Mode == "" && input.Content == "" && input.Policy != nil
			} else if input.Name != "" || input.Policy != nil {
				allowed = false
			}
			if err != nil || decodeErr != nil || decoder.Decode(new(any)) != io.EOF || r.URL.RawQuery != "" || !allowed {
				forbidden.Add(1)
				t.Logf("fixture rejected synthetic profile action=%q readErr=%v decodeErr=%v", input.Action, err, decodeErr)
				writeJSON(w, 403, errorResponse{Error: "fixture allows only synthetic local edit/delete/switch or policy save"})
				return
			}
			if input.Action == "update-policy" {
				policySaves.Add(1)
			} else if profileFailures[input.Action].Swap(false) {
				writeJSON(w, 503, errorResponse{Error: "Synthetic profile " + input.Action + " failure; saved data must remain"})
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		case "POST /api/components":
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
			var input struct {
				Component string `json:"component"`
				Action    string `json:"action"`
				Confirm   bool   `json:"confirm"`
			}
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			if err != nil || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || r.URL.RawQuery != "" {
				// These requests cannot pass the real API's pre-operation validation.
				r.Body = io.NopCloser(bytes.NewReader(body))
				routes.ServeHTTP(w, r)
				return
			}
			if input.Action == "install" || input.Action == "rollback" {
				installs.Add(1)
				writeJSON(w, 403, errorResponse{Error: "fixture never installs or rolls back components"})
				return
			}
			if input.Component == "launcher" {
				writeJSON(w, 409, errorResponse{Error: errComponentUnconfigured.Error()})
				return
			}
			if componentRepository(input.Component) == "" || (input.Action != "check" && input.Action != "download") {
				writeJSON(w, 400, errorResponse{Error: "fixture accepts only fixed component check/download"})
				return
			}
			mocks.Add(1)
			if input.Action == "check" {
				manager.setProgress(input.Component, "checking", 0, 0, nil)
				select {
				case <-r.Context().Done():
					return
				case <-time.After(1200 * time.Millisecond):
				}
				manager.mu.Lock()
				view := manager.views[input.Component]
				view.Available = &componentRelease{Component: input.Component, Repository: componentRepository(input.Component), Version: "v99.0.0-fixture", Asset: componentAsset{ID: 1, Name: "synthetic-never-downloaded.zip", Size: 100, Digest: "sha256:" + strings.Repeat("c", 64)}}
				view.CheckedAt = time.Now().UTC().Format(time.RFC3339Nano)
				manager.views[input.Component] = view
				manager.mu.Unlock()
				manager.setProgress(input.Component, "checked", 0, 0, nil)
			} else {
				manager.setProgress(input.Component, "downloading", 25, 100, nil)
				select {
				case <-r.Context().Done():
					return
				case <-time.After(1800 * time.Millisecond):
				}
				manager.mu.Lock()
				manager.prepared[input.Component] = componentDownload{ID: strings.Repeat("d", 32)}
				manager.mu.Unlock()
				manager.setProgress(input.Component, "ready", 100, 100, nil)
			}
			writeJSON(w, 200, map[string]any{"simulatedNetworkResponse": true, "installed": false})
			return
		case "GET /", "GET /favicon.ico", "GET /api/state", "GET /api/profiles", "GET /api/config", "GET /api/rules", "GET /api/events", "GET /api/overrides", "POST /api/overrides", "POST /api/config/preview", "GET /api/components":
			// Candidate save/preview use only local synthetic profiles and -t validator.
		default:
			forbidden.Add(1)
			writeJSON(w, 403, errorResponse{Error: "operation forbidden in isolated OPT-005/007/008 fixture"})
			return
		}
		routes.ServeHTTP(w, r)
	})
	server.Start()
	browserDir := filepath.Join(runDir, "browser")
	if err := os.Mkdir(browserDir, 0700); err != nil {
		t.Fatal(err)
	}
	node := os.Getenv("MIHOMOLITE_TEST_NODE")
	if node == "" {
		node, err = exec.LookPath("node.exe")
		if err != nil {
			t.Fatal("isolated Edge requires Node on PATH or MIHOMOLITE_TEST_NODE")
		}
	} else if !filepath.IsAbs(node) {
		t.Fatal("MIHOMOLITE_TEST_NODE must be an absolute executable path")
	}
	t.Cleanup(func() {
		if transport.calls.Load() != 0 || installs.Load() != 0 || forbidden.Load() != 0 {
			t.Errorf("unsafe fixture requests: network=%d installs=%d forbidden=%d", transport.calls.Load(), installs.Load(), forbidden.Load())
		}
		if _, err := os.Stat(filepath.Join(app.dataDir, "runtime.yaml")); !errors.Is(err, os.ErrNotExist) {
			t.Error("candidate UI wrote a runtime configuration")
		}
		for path, want := range immutable {
			data, err := os.ReadFile(path)
			if err != nil || sha256.Sum256(data) != want {
				t.Errorf("synthetic source/component unexpectedly changed: %s", filepath.Base(path))
			}
		}
		if state := app.State(); state.Running || state.ProxyEnabled || state.ConnectionRetry.Active {
			t.Error("fixture unexpectedly started a core/proxy/retry")
		}
	})
	runDraftBrowserNode(t, node, filepath.Join(root, "tests", "browser-opt005007008-smoke.cjs"), browserDir, fixture)
	if _, err := LoadSettings(filepath.Join(app.baseDir, "launcher.json")); err != nil {
		t.Fatalf("isolated policy settings cannot be reloaded: %v", err)
	}
}
