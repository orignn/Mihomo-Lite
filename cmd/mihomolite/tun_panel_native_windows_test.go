package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// This runs the verified cached core at ordinary privilege, with no TUN, DNS,
// proxy listeners, subscriptions, providers or changes to Windows settings.
func TestTunPanelPinnedCore(t *testing.T) {
	core := os.Getenv("MIHOMO_TEST_TUN_CONFIG_CORE")
	if core == "" {
		t.Skip("set MIHOMO_TEST_TUN_CONFIG_CORE to the verified pinned core")
	}
	if !filepath.IsAbs(core) {
		t.Fatal("core path must be absolute")
	}
	g, err := newTunPanelGateway()
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	profile, err := g.configure([]byte("mode: rule\nlog-level: silent\nproxies: []\nproxy-groups:\n  - name: 测试组\n    type: select\n    proxies: [DIRECT, REJECT]\nrules: ['MATCH,DIRECT']\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, core, "-d", dir, "-f", "-")
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(profile)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	g.corePID.Store(uint32(cmd.Process.Pid))
	for !g.ready(ctx) {
		select {
		case <-ctx.Done():
			t.Fatal("core API not ready")
		case <-time.After(40 * time.Millisecond):
		}
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	request := func(method, path, secret, body string) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(g.port)+path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, data
	}
	if code, _ := request("GET", "/proxies", "wrong", ""); code != 401 {
		t.Fatalf("wrong credential: %d", code)
	}
	if code, _ := request("PUT", "/proxies/%E6%B5%8B%E8%AF%95%E7%BB%84", g.secret, `{"name":"REJECT"}`); code != 204 {
		t.Fatalf("selection: %d", code)
	}
	code, data := request("GET", "/proxies/%E6%B5%8B%E8%AF%95%E7%BB%84", g.secret, "")
	var group struct {
		Now string `json:"now"`
	}
	if code != 200 || json.Unmarshal(data, &group) != nil || group.Now != "REJECT" {
		t.Fatal("selection not applied")
	}
	for _, endpoint := range []struct{ method, path string }{{"PUT", "/configs"}, {"POST", "/restart"}, {"POST", "/upgrade"}, {"DELETE", "/connections"}, {"GET", "/group/a/delay"}} {
		if code, _ := request(endpoint.method, endpoint.path, g.secret, `{}`); code != 403 {
			t.Fatalf("unsafe endpoint %s: %d", endpoint.path, code)
		}
	}
	code, data = request("GET", "/configs", g.secret, "")
	if code != 200 || bytes.Contains(data, []byte(g.backendSecret)) {
		t.Fatal("unsafe configs response")
	}
	// Exercise both proxy hops used by Zashboard, not just the helper endpoint.
	app := testApplication(t)
	app.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	uiDir := filepath.Join(app.dataDir, "ui")
	if err := os.MkdirAll(uiDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("synthetic UI"), 0600); err != nil {
		t.Fatal(err)
	}
	runtime, panel, err := app.startTunPanel(&tunProcess{panelPort: g.port, panelSecret: g.secret})
	if err != nil || panel == nil {
		t.Fatalf("ordinary panel setup: %v", err)
	}
	defer panel.Close()
	uiResponse, err := client.Get(runtime.PanelURL)
	if err != nil {
		t.Fatal("ordinary UI request failed")
	}
	uiHTML, readErr := io.ReadAll(uiResponse.Body)
	uiResponse.Body.Close()
	if uiResponse.StatusCode != 200 || readErr != nil || !bytes.Contains(uiHTML, []byte("mihomolite-tun-session")) || bytes.Contains(uiHTML, []byte(g.backendSecret)) || bytes.Contains(uiHTML, []byte(g.secret)) {
		t.Fatal("ordinary UI must contain bootstrap but not controller credentials")
	}
	ws := dialTunPanelWebsocket(t, "http://127.0.0.1:"+strconv.Itoa(runtime.APIPort), "/connections?interval=100&token="+g.secret, "")
	for i := 0; i < 2; i++ {
		var snapshot map[string]json.RawMessage
		if err := websocket.JSON.Receive(ws, &snapshot); err != nil {
			t.Fatalf("pinned connection stream frame: %v", err)
		}
		if snapshot["connections"] == nil || snapshot["downloadTotal"] == nil || snapshot["uploadTotal"] == nil {
			t.Fatal("incomplete pinned connection snapshot")
		}
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	var frame string
	if err := websocket.Message.Receive(ws, &frame); err == nil {
		t.Fatal("pinned stream survived helper shutdown")
	} else if timeout, ok := err.(interface{ Timeout() bool }); ok && timeout.Timeout() {
		t.Fatal("pinned stream only stopped at client timeout")
	}
}
