package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Two independent ordinary-privilege pinned cores simulate helper restarts.
// This neither enables TUN/DNS/proxy listeners nor uses any real subscription.
func TestTunSelectionsPinnedCoreRestart(t *testing.T) {
	core := os.Getenv("MIHOMO_TEST_TUN_CONFIG_CORE")
	if core == "" {
		t.Skip("set MIHOMO_TEST_TUN_CONFIG_CORE to the verified pinned core")
	}
	if !filepath.IsAbs(core) {
		t.Fatal("core path must be absolute")
	}
	start := func() (*tunPanelGateway, func()) {
		g, err := newTunPanelGateway()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		profile, err := g.configure([]byte("mode: rule\nlog-level: silent\nprofile: {store-selected: false, store-fake-ip: false}\nproxies: []\nproxy-groups:\n  - name: 节点选择\n    type: select\n    proxies: [DIRECT, 手动选择]\n  - name: 手动选择\n    type: select\n    proxies: [DIRECT, REJECT]\nrules: ['MATCH,DIRECT']\n"))
		if err != nil {
			g.Close()
			cancel()
			t.Fatal(err)
		}
		dir := t.TempDir()
		cmd := exec.CommandContext(ctx, core, "-d", dir, "-f", "-")
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(profile)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if err := cmd.Start(); err != nil {
			g.Close()
			cancel()
			t.Fatal(err)
		}
		var once sync.Once
		stop := func() { once.Do(func() { g.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait(); cancel() }) }
		t.Cleanup(stop)
		g.corePID.Store(uint32(cmd.Process.Pid))
		for !g.ready(ctx) {
			select {
			case <-ctx.Done():
				t.Fatal("isolated core API not ready")
			case <-time.After(30 * time.Millisecond):
			}
		}
		return g, stop
	}
	a := testApplication(t)
	a.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := atomicWrite(filepath.Join(a.dataDir, "ui", "index.html"), []byte("synthetic UI"), 0600); err != nil {
		t.Fatal(err)
	}
	identity := profileIdentity{ID: strings.Repeat("a", 64)}
	state, err := a.loadTunSelections(identity, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, stopFirst := start()
	runtime, panel, err := a.startTunPanel(&tunProcess{panelPort: first.port, panelSecret: first.secret, selections: state})
	if err != nil || panel == nil {
		t.Fatal("ordinary panel unavailable")
	}
	t.Cleanup(func() { panel.Close() })
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	for group, choice := range map[string]string{"节点选择": "手动选择", "手动选择": "REJECT"} {
		body, _ := json.Marshal(map[string]string{"name": choice})
		r, _ := http.NewRequest("PUT", "http://127.0.0.1:"+strconv.Itoa(runtime.APIPort)+"/proxies/"+url.PathEscape(group), bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+first.secret)
		response, err := client.Do(r)
		if err != nil {
			t.Fatal("first-session selection failed")
		}
		response.Body.Close()
		if response.StatusCode != 204 {
			t.Fatalf("first-session selection status: %d", response.StatusCode)
		}
	}
	_ = panel.Close()
	stopFirst()
	state.close()
	// Reload from disk, do not reuse the previous session's in-memory map/token.
	saved, err := a.loadTunSelections(identity, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := start()
	if second.secret == first.secret {
		t.Fatal("gateway credentials reused")
	}
	if err := saved.restore(context.Background(), &tunProcess{panelPort: second.port, panelSecret: second.secret}); err != nil {
		t.Fatal(err)
	}
	for group, choice := range map[string]string{"节点选择": "手动选择", "手动选择": "REJECT"} {
		r, _ := http.NewRequest("GET", "http://127.0.0.1:"+strconv.Itoa(second.port)+"/proxies/"+url.PathEscape(group), nil)
		r.Header.Set("Authorization", "Bearer "+second.secret)
		response, err := client.Do(r)
		if err != nil {
			t.Fatal("second-session query failed")
		}
		var data struct {
			Now string `json:"now"`
		}
		err = json.NewDecoder(response.Body).Decode(&data)
		response.Body.Close()
		if response.StatusCode != 200 || err != nil || data.Now != choice {
			t.Fatal("selection reset after independent core restart")
		}
	}
	raw, _ := os.ReadFile(saved.path)
	if bytes.Contains(raw, []byte(first.secret)) || bytes.Contains(raw, []byte(second.secret)) || bytes.Contains(raw, []byte(second.backendSecret)) {
		t.Fatal("controller credentials saved")
	}
}
