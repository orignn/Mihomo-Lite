//go:build windows

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const micaPolishBrowserGate = "MIHOMOLITE_TEST_UI_MICA_POLISH_BROWSER"

// TestUIMicaPolishBrowser is an opt-in real-Edge UI check, not a launcher or
// core test. Set MIHOMOLITE_TEST_UI_MICA_POLISH_BROWSER=1 and run:
// go test -count=1 -v ./cmd/mihomolite -run '^TestUIMicaPolishBrowser$'
func TestUIMicaPolishBrowser(t *testing.T) {
	if os.Getenv(micaPolishBrowserGate) != "1" {
		t.Skip("opt in with " + micaPolishBrowserGate + "=1")
	}
	root := draftTestWorkspace(t)
	script := filepath.Join(root, "tests", "browser-ui-mica-polish-smoke.cjs")
	if !fileExists(script) {
		t.Fatal("browser regression script not found")
	}
	node, err := exec.LookPath("node.exe")
	if err != nil {
		t.Fatalf("Node 22+ is required: %v", err)
	}
	fixture := syntheticDraftFixture()
	fixture.Edge = findDraftBrowserEdge(t)
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	fixture.Token = hex.EncodeToString(nonce[:])

	base := filepath.Join(root, ".cache", "tests", "ui-mica-polish")
	if err := checkBackupPath(base); err != nil {
		t.Fatalf("unsafe browser artifact path: %v", err)
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	runDir, err := os.MkdirTemp(base, "run-")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkBackupPath(runDir); err != nil {
		t.Fatalf("unsafe browser run path: %v", err)
	}
	temp := filepath.Join(runDir, "tmp")
	if err := os.Mkdir(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", temp)
	t.Setenv("TMP", temp)
	t.Logf("isolated Edge artifacts: %s", runDir)
	source, err := os.ReadFile(filepath.Join(root, "cmd", "mihomolite", "single-file.html"))
	if err != nil {
		t.Fatal(err)
	}
	if string(source) != indexHTML {
		t.Fatal("compiled indexHTML does not match the single-file.html source")
	}
	t.Logf("single-file.html equals embedded indexHTML; HTML SHA-256: %x", sha256.Sum256(source))

	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	address := server.Listener.Addr().String()
	if !strings.HasPrefix(address, "127.0.0.1:") || strings.HasSuffix(address, ":17653") {
		t.Fatal("fixture requires an ephemeral IPv4 loopback port outside the daily launcher")
	}
	fixture.URL = "http://" + address
	server.Config.Handler = micaPolishBrowserRoutes(address, fixture)
	server.Config.ReadHeaderTimeout = 5 * time.Second
	server.Start()
	runDraftBrowserNode(t, node, script, runDir, fixture)
}

// The only real application output served here is indexHTML. All API replies
// are synthetic: no Application, registry, proxy, file store, or dialing code.
func micaPolishBrowserRoutes(address string, fixture draftBrowserFixture) http.Handler {
	active, subscription := fixture.Profiles[0], fixture.Profiles[1]
	port := func(n int) PortOption { return PortOption{Mode: "fixed", Port: n} }
	ports := PortSettings{Proxy: port(27890), Backend: port(29091), Panel: port(29090), Web: port(27653)}
	settings := RuntimeSettings{Ports: ports, ActivePorts: ports, SilentStart: true,
		ConnectionPolicy: ConnectionPolicy{MaxRetries: 3, InitialDelaySeconds: 2, MaxDelaySeconds: 30}}
	state := State{RuntimeSettings: settings, Version: fixture.Version, ConnectionMode: "system",
		HasConfig: true, CoreReady: true, PanelReady: true, CanImport: true, CanConnect: true, ConfigName: active.Name,
		MixedPort: ports.Proxy.Port, APIPort: ports.Panel.Port, ProfileCount: 2, ProfileRevision: 1, CustomRules: 1}
	setRunning := func(s *State, ready bool) {
		s.Running, s.CanConnect, s.CanDisconnect = true, false, true
		s.RunningProfileID, s.RunningProfileName = active.ID, active.Name
		s.ProxyEnabled = ready && s.ConnectionMode == "system"
		s.TunEnabled = ready && s.ConnectionMode == "tun"
		s.HasPanelURL, s.PanelURL = ready, fixture.URL+"/fixture-panel-not-opened"
	}
	var fixtureMu sync.Mutex
	keyboardMode := "system"
	searchRules := []CustomRule{fixture.Rule,
		{ID: "fixture-search-middle", Type: "IP-CIDR", Value: "192.0.2.0/24", Policy: "REJECT", Enabled: true},
		{ID: "fixture-search-last", Type: "DOMAIN-SUFFIX", Value: "tail.browser-fixture.invalid", Policy: "DIRECT", Note: "专用 Marker", Enabled: true},
	}
	const gibibyte = int64(1 << 30)
	profiles := map[string]any{"activeId": active.ID, "profiles": []map[string]any{
		{"id": active.ID, "name": active.Name, "source": "local", "active": true},
		{"id": subscription.ID, "name": subscription.Name, "source": "subscription", "url": fixture.URL + "/fixture-unused",
			"nodes": 1, "hasUpdateDiff": true, "autoUpdateHours": subscription.AutoHours,
			"traffic": map[string]any{"upload": 12 * gibibyte, "download": 28 * gibibyte, "total": 100 * gibibyte, "source": "header"}},
	}}
	before := "# far-before\n# far-top\n# before-3\n# before-2\n# before-1\nlog-level: warning\n# after-1\n# after-2\n# after-3\n# far-bottom\n# far-after"
	after := strings.Replace(before, "log-level: warning", "log-level: info\nmode: rule", 1)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != address || r.Header.Get(draftBrowserFixtureHeader) != fixture.Token {
			http.Error(w, "private loopback fixture required", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		ok := func(data any) { writeJSON(w, http.StatusOK, data) }
		scenario := r.Header.Get("X-Mihomo-Mica-Fixture-Scenario")
		switch r.Method + " " + r.URL.Path {
		case "GET /":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, indexHTML)
		case "GET /api/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, ": synthetic fixture\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case "GET /api/state":
			current := state
			switch scenario {
			case "clipboard", "viewports", "appearance", "profile-menu-touch", "profile-menu-edge-touch":
				setRunning(&current, true)
				current.ProfilePending = scenario == "appearance" // Expose a primary action while the port chip is visible.
			case "keyboard":
				fixtureMu.Lock()
				current.ConnectionMode = keyboardMode
				fixtureMu.Unlock()
			case "titles":
				switch r.Header.Get("X-Mihomo-Mica-Fixture-State") {
				case "busy":
					setRunning(&current, false) // Busy takes precedence over attention.
					current.Busy = true
				case "attention":
					setRunning(&current, false)
				case "system":
					setRunning(&current, true)
				case "tun":
					current.ConnectionMode = "tun"
					setRunning(&current, true)
				}
			}
			ok(current)
		case "PUT /api/connection-mode":
			var input struct{ Mode string }
			if scenario != "keyboard" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<10)).Decode(&input) != nil || (input.Mode != "tun" && input.Mode != "system") {
				http.Error(w, "only synthetic keyboard connection-mode changes are allowed", http.StatusForbidden)
				return
			}
			fixtureMu.Lock()
			keyboardMode = input.Mode
			fixtureMu.Unlock()
			current := state
			current.ConnectionMode = input.Mode
			ok(current)
		case "GET /api/profiles":
			ok(profiles)
		case "GET /api/profiles/" + subscription.ID + "/update-diff":
			ok(map[string]string{"before": before, "after": after, "at": "2026-01-01T00:00:00Z"})
		case "GET /api/rules":
			rules := []CustomRule{fixture.Rule}
			if scenario == "rule-search" {
				fixtureMu.Lock()
				rules = searchRules
				fixtureMu.Unlock()
			}
			ok(map[string]any{"rules": rules, "policies": []string{"DIRECT", "REJECT"}, "unifiedPolicy": "DIRECT"})
		case "PUT /api/rules":
			var input struct{ Rules []CustomRule }
			if scenario != "rule-search" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&input) != nil || len(input.Rules) != 3 {
				http.Error(w, "only the synthetic rule-search save is allowed", http.StatusForbidden)
				return
			}
			fixtureMu.Lock()
			searchRules = input.Rules
			fixtureMu.Unlock()
			ok(map[string]bool{"applied": false})
		case "GET /api/rules/test":
			ok(map[string]any{"status": "matched", "matched": fixture.Rule})
		case "GET /api/core-logs":
			ok(map[string]string{"text": "00:30:05.001  INFO   [TCP] 192.0.2.4:50123(client.exe) --> " + fixture.Rule.Value + ":443 match Domain(" + fixture.Rule.Value + ") using DIRECT\r\n" +
				`time="2026-12-11T00:30:06.123456789+08:00" level=info msg="[UDP] 192.0.2.4:53530 --> block.example.invalid:53 match Match using Block[REJECT]"` + "\n" +
				"00:30:06.500  INFO   [TCP] 192.0.2.4:50124 --> www.example.invalid:443 match Match using Proxy[Synthetic node]\r\n" +
				"00:30:07.000  INFO   Start initial compatible provider synthetic alpha\r\n" +
				"00:30:07.001  INFO   Start initial compatible provider synthetic beta\r\n" +
				"00:30:07.002  INFO   Start initial compatible provider synthetic gamma\r\n" +
				"00:30:08.012  ERROR  synthetic Error connecting to fixture\n\n" +
				"00:30:09.345  WARN   synthetic Warning DNS fallback for docs.example.invalid  \n" +
				"00:30:10.456  WARN   synthetic Warning policy returned DIRECT for status.example.invalid\n" +
				"00:30:11.567  WARN   synthetic Warning cached resolution for assets.example.invalid\n", "file": "fixture-core.log"})
		case "GET /api/logs":
			if r.URL.Query().Get("format") != "text" {
				http.Error(w, "expected current log text request", http.StatusBadRequest)
				return
			}
			ok(map[string]string{"text": "00:30:00.010  INFO   启动器合成：已就绪\r\n00:30:12.345  ERROR  启动器合成：连接失败 | error=fixture\r\n", "file": "fixture-launcher.log"})
		case "GET /api/settings":
			ok(settings)
		case "GET /api/overrides":
			ok(map[string]any{"yaml": "log-level: warning\n", "simple": map[string]any{"logLevel": "warning", "logEditable": true, "dnsEditable": true}})
		case "POST /api/import":
			// Match the real API's encoded request ceiling; do not validate or write YAML.
			var input struct{ Content string }
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&input) != nil || input.Content == "" {
				http.Error(w, "expected a nonempty synthetic config within the JSON request limit", http.StatusBadRequest)
				return
			}
			ok(map[string]any{"requiresReconnect": false, "fixtureBytes": len(input.Content)})
		case "POST /api/profiles", "POST /api/overrides":
			var body map[string]any
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<10)).Decode(&body); err != nil || body == nil {
				http.Error(w, "expected synthetic operation payload", http.StatusBadRequest)
				return
			}
			switch r.URL.Path {
			case "/api/profiles":
				if body["action"] != "add-url" && body["action"] != "update-policy" {
					http.Error(w, "profile operation disabled in browser fixture", http.StatusForbidden)
					return
				}
				ok(profiles)
			default:
				ok(map[string]bool{"requiresReconnect": false})
			}
		default:
			http.Error(w, "operation disabled in browser fixture", http.StatusForbidden)
		}
	})
}
