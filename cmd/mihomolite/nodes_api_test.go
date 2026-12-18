package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNodesAPIDisconnectedReturnsConflict(t *testing.T) {
	a, _, _ := connectionPolicyTestApp(t)
	handler := a.Routes()
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/nodes/proxies", ""},
		{http.MethodPut, "/api/nodes/select", `{"group":"统一代理","name":"节点A"}`},
		{http.MethodPost, "/api/nodes/delay", `{"kind":"group","name":"统一代理"}`},
		{http.MethodGet, "/api/nodes/connections", ""},
		{http.MethodGet, "/api/nodes/logs", ""},
		{http.MethodGet, "/api/nodes/rules", ""},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Host = "127.0.0.1:17653"
		if tc.method != http.MethodGet {
			req.Header.Set("X-Mihomo-Lite", "1")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s %s while disconnected: got %d, want 409", tc.method, tc.path, rec.Code)
		}
	}
}

func TestNodesAPIProxiesSelectDelayAndConnections(t *testing.T) {
	const testSecret = "nodes-test-secret-token"
	var mu sync.Mutex
	selected := map[string]string{}
	var seenQueries []string

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSecret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"proxies": map[string]any{
					"GLOBAL": map[string]any{"type": "Selector", "now": "自动选择", "all": []string{"自动选择", "手动选择", "统一代理"}},
					"自动选择": map[string]any{"type": "URLTest", "now": "香港 01", "all": []string{"香港 01", "日本 01"}},
					"手动选择": map[string]any{"type": "Selector", "now": "日本 01", "all": []string{"香港 01", "日本 01"}},
					"统一代理": map[string]any{"type": "Selector", "now": "手动选择", "all": []string{"手动选择", "自动选择", "DIRECT"}},
					"香港 01": map[string]any{"type": "Shadowsocks", "history": []map[string]int{{"delay": 0}, {"delay": 88}}},
					"日本 01": map[string]any{"type": "Trojan", "history": []map[string]int{{"delay": 145}}},
					"DIRECT": map[string]any{"type": "Direct"},
				},
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
			group := strings.TrimPrefix(r.URL.Path, "/proxies/")
			var body struct {
				Name string `json:"name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			selected[group] = body.Name
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/delay"):
			mu.Lock()
			seenQueries = append(seenQueries, r.URL.Path+"?"+r.URL.RawQuery)
			mu.Unlock()
			if strings.HasPrefix(r.URL.Path, "/group/") {
				_ = json.NewEncoder(w).Encode(map[string]int{"香港 01": 66, "日本 01": 0})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]int{"delay": 72})
			}
		case r.Method == http.MethodGet && r.URL.Path == "/connections":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"uploadTotal":   1024,
				"downloadTotal": 4096,
				"connections": []map[string]any{
					{
						"id": "c1", "upload": 100, "download": 200, "start": "2026-12-12T10:00:00Z",
						"chains": []string{"香港 01", "手动选择", "统一代理"},
						"rule":   "DOMAIN-SUFFIX", "rulePayload": "example.com",
						"metadata": map[string]string{
							"network": "tcp", "host": "api.example.com", "destinationPort": "443", "process": "chrome.exe",
						},
					},
					{
						"id": "c2", "upload": 50, "download": 60, "start": "2026-12-12T10:05:00Z",
						"chains": []string{"DIRECT"},
						"rule":   "PROCESS-NAME", "rulePayload": "remote-control.exe",
						"metadata": map[string]string{
							"network": "UDP", "destinationIP": "192.0.2.10", "destinationPort": "53",
							"processPath": `C:\Apps\remote-control.exe`,
						},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer backend.Close()
	parsed, _ := url.Parse(backend.URL)
	port, _ := strconv.Atoi(parsed.Port())

	a, _, _ := connectionPolicyTestApp(t)
	a.core = &coreSession{ready: true}
	a.runtime = RuntimeConfig{BackendPort: port, Secret: testSecret}
	handler := a.Routes()

	// 1. Proxies ordering and fields
	req := httptest.NewRequest(http.MethodGet, "/api/nodes/proxies", nil)
	req.Host = "127.0.0.1:17653"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes/proxies: %d %s", rec.Code, rec.Body.String())
	}
	var proxiesResp nodesProxiesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &proxiesResp); err != nil {
		t.Fatal(err)
	}
	if proxiesResp.Mode != connectionModeSystem || len(proxiesResp.Groups) != 3 {
		t.Fatalf("unexpected proxies response: %+v", proxiesResp)
	}
	if proxiesResp.Groups[0].Name != "统一代理" || !proxiesResp.Groups[0].CanSelect {
		t.Fatalf("expected 统一代理 first and selectable, got %+v", proxiesResp.Groups[0])
	}
	if proxiesResp.Groups[1].Name != "自动选择" || proxiesResp.Groups[1].CanSelect {
		t.Fatalf("expected 自动选择 second and non-selectable, got %+v", proxiesResp.Groups[1])
	}
	if proxiesResp.Groups[1].All[0].Delay != 88 {
		t.Fatalf("expected latest positive delay 88, got %+v", proxiesResp.Groups[1].All[0])
	}

	// 2. Select valid and invalid names
	req = httptest.NewRequest(http.MethodPut, "/api/nodes/select", bytes.NewBufferString(`{"group":"手动选择","name":"香港 01"}`))
	req.Host = "127.0.0.1:17653"
	req.Header.Set("X-Mihomo-Lite", "1")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || selected["手动选择"] != "香港 01" {
		t.Fatalf("PUT /api/nodes/select failed: %d selected=%v", rec.Code, selected)
	}

	req = httptest.NewRequest(http.MethodPut, "/api/nodes/select", bytes.NewBufferString(`{"group":"../evil","name":"香港 01"}`))
	req.Host = "127.0.0.1:17653"
	req.Header.Set("X-Mihomo-Lite", "1")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal group name, got %d", rec.Code)
	}

	// 3. Delay (proxy and group)
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/delay", bytes.NewBufferString(`{"kind":"proxy","name":"香港 01"}`))
	req.Host = "127.0.0.1:17653"
	req.Header.Set("X-Mihomo-Lite", "1")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"delay":72`) {
		t.Fatalf("proxy delay failed: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/nodes/delay", bytes.NewBufferString(`{"kind":"group","name":"手动选择"}`))
	req.Host = "127.0.0.1:17653"
	req.Header.Set("X-Mihomo-Lite", "1")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"香港 01":66`) || strings.Contains(rec.Body.String(), "日本 01") {
		t.Fatalf("group delay failed: %d %s", rec.Code, rec.Body.String())
	}
	for _, seen := range seenQueries {
		if !strings.Contains(seen, "timeout=5000") || !strings.Contains(seen, "gstatic.com%2Fgenerate_204") {
			t.Fatalf("delay query did not use fixed safe target: %s", seen)
		}
	}

	// 4. Connections ordering, chain reversal, and process basename fallback
	req = httptest.NewRequest(http.MethodGet, "/api/nodes/connections", nil)
	req.Host = "127.0.0.1:17653"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes/connections: %d %s", rec.Code, rec.Body.String())
	}
	var connResp nodesConnectionsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &connResp); err != nil {
		t.Fatal(err)
	}
	if connResp.Count != 2 || len(connResp.Connections) != 2 {
		t.Fatalf("unexpected connections count: %+v", connResp)
	}
	// Newer connection c2 comes first.
	if connResp.Connections[0].ID != "c2" || connResp.Connections[0].Process != "remote-control.exe" || connResp.Connections[0].Host != "192.0.2.10" {
		t.Fatalf("unexpected first connection: %+v", connResp.Connections[0])
	}
	wantChains := []string{"统一代理", "手动选择", "香港 01"}
	if !reflect.DeepEqual(connResp.Connections[1].Chains, wantChains) {
		t.Fatalf("chains = %v, want %v", connResp.Connections[1].Chains, wantChains)
	}
	if !reflect.DeepEqual(connResp.Groups, []string{"DIRECT", "手动选择", "统一代理", "香港 01"}) {
		t.Fatalf("groups = %v", connResp.Groups)
	}
}

func TestNodesAPIRulesAndFiltering(t *testing.T) {
	const testSecret = "nodes-rules-secret"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSecret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/rules" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rules": []map[string]any{
					{"type": "PROCESS-NAME", "payload": "remote.exe", "proxy": "DIRECT", "size": 0},
					{"type": "DOMAIN-SUFFIX", "payload": "openai.com", "proxy": "统一代理", "size": 0},
					{"type": "RULE-SET", "payload": "reject-list", "proxy": "REJECT", "size": 4200},
					{"type": "MATCH", "payload": "", "proxy": "统一代理", "size": 0},
				},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer backend.Close()
	parsed, _ := url.Parse(backend.URL)
	port, _ := strconv.Atoi(parsed.Port())

	a, _, _ := connectionPolicyTestApp(t)
	a.core = &coreSession{ready: true}
	a.runtime = RuntimeConfig{BackendPort: port, Secret: testSecret}
	handler := a.Routes()

	// Unfiltered response
	req := httptest.NewRequest(http.MethodGet, "/api/nodes/rules", nil)
	req.Host = "127.0.0.1:17653"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes/rules: %d %s", rec.Code, rec.Body.String())
	}
	var all nodesRulesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	if all.Total != 4 || all.Matched != 4 || all.Truncated || len(all.Rules) != 4 {
		t.Fatalf("unexpected rules response: %+v", all)
	}
	if all.Rules[2].Index != 3 || all.Rules[2].Size != 4200 || all.Rules[2].Proxy != "REJECT" {
		t.Fatalf("unexpected 3rd rule: %+v", all.Rules[2])
	}

	// Filtered by query and proxy keeps original 1-based Index
	req = httptest.NewRequest(http.MethodGet, "/api/nodes/rules?q=openai&proxy=%E7%BB%9F%E4%B8%80%E4%BB%A3%E7%90%86", nil)
	req.Host = "127.0.0.1:17653"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered GET /api/nodes/rules: %d %s", rec.Code, rec.Body.String())
	}
	var filtered nodesRulesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &filtered); err != nil {
		t.Fatal(err)
	}
	if filtered.Total != 4 || filtered.Matched != 1 || len(filtered.Rules) != 1 || filtered.Rules[0].Index != 2 {
		t.Fatalf("unexpected filtered rules: %+v", filtered)
	}
}

func TestNodesAPILiveLogsIncrementalAndReset(t *testing.T) {
	a, _, _ := connectionPolicyTestApp(t)
	a.core = &coreSession{ready: true}
	a.runtime = RuntimeConfig{BackendPort: 19090, Secret: "secret"}
	handler := a.Routes()

	buf := a.liveLogBuffer()
	buf.Reset()
	buf.Append(time.Date(2026, 12, 14, 21, 0, 1, 0, time.Local), "info", "[TCP] 127.0.0.1:1000 --> example.com:443 match DOMAIN-SUFFIX(example.com) using 统一代理[香港 01]")
	buf.Append(time.Date(2026, 12, 14, 21, 0, 2, 0, time.Local), "warning", "dns query timeout")

	req := httptest.NewRequest(http.MethodGet, "/api/nodes/logs", nil)
	req.Host = "127.0.0.1:17653"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes/logs: %d %s", rec.Code, rec.Body.String())
	}
	var first nodesLogsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if first.LatestSeq != 2 || len(first.Entries) != 2 || first.Reset || first.Entries[1].Level != "WARN" {
		t.Fatalf("unexpected first logs response: %+v", first)
	}

	// Incremental fetch with since=2 returns empty until a new line arrives.
	buf.Append(time.Date(2026, 12, 14, 21, 0, 3, 0, time.Local), "error", "dial failed")
	req = httptest.NewRequest(http.MethodGet, "/api/nodes/logs?since=2", nil)
	req.Host = "127.0.0.1:17653"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var inc nodesLogsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &inc); err != nil {
		t.Fatal(err)
	}
	if inc.LatestSeq != 3 || inc.Reset || len(inc.Entries) != 1 || inc.Entries[0].Seq != 3 {
		t.Fatalf("unexpected incremental logs: %+v", inc)
	}

	// Reset buffer simulates reconnect; stale since triggers reset=true.
	buf.Reset()
	buf.Append(time.Date(2026, 12, 14, 21, 1, 0, 0, time.Local), "info", "reconnected")
	req = httptest.NewRequest(http.MethodGet, "/api/nodes/logs?since=3", nil)
	req.Host = "127.0.0.1:17653"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var afterReset nodesLogsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &afterReset); err != nil {
		t.Fatal(err)
	}
	if !afterReset.Reset || afterReset.LatestSeq != 1 || len(afterReset.Entries) != 1 {
		t.Fatalf("expected reset=true after reconnect, got %+v", afterReset)
	}

	// Invalid cursor returns 400
	req = httptest.NewRequest(http.MethodGet, "/api/nodes/logs?since=abc", nil)
	req.Host = "127.0.0.1:17653"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid since, got %d", rec.Code)
	}
}

func TestTunLogCollectorStreamsToBufferAndSessionFile(t *testing.T) {
	const tunSecret = "tun-log-stream-secret"
	streamRelease := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tunSecret || r.URL.Path != "/logs" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(`{"type":"info","payload":"[TCP] 198.18.0.1:50000 --> api.github.com:443 match DOMAIN-SUFFIX(github.com) using 统一代理[香港 01]"}` + "\n"))
		_, _ = w.Write([]byte(`{"type":"warning","payload":"tun dns fallback"}` + "\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-streamRelease:
		}
	}))
	defer func() {
		close(streamRelease)
		gateway.Close()
	}()
	parsed, _ := url.Parse(gateway.URL)
	port, _ := strconv.Atoi(parsed.Port())

	a, _, _ := connectionPolicyTestApp(t)
	tunProc := &tunProcess{done: make(chan struct{}), panelPort: port, panelSecret: tunSecret}
	session := &coreSession{ready: true, tun: tunProc}
	a.core = session
	a.runtime = RuntimeConfig{APIPort: port, Secret: tunSecret}
	a.liveLogBuffer().Reset()
	a.startTunLogCollector(session, nodesUpstream{port: port, secret: tunSecret, mode: connectionModeTun})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		entries, _, _ := a.liveLogBuffer().Snapshot(0, 10)
		if len(entries) >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	handler := a.Routes()
	req := httptest.NewRequest(http.MethodGet, "/api/nodes/logs", nil)
	req.Host = "127.0.0.1:17653"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/nodes/logs in TUN mode: %d %s", rec.Code, rec.Body.String())
	}
	var resp nodesLogsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Mode != connectionModeTun || len(resp.Entries) < 2 {
		t.Fatalf("expected TUN live logs, got %+v", resp)
	}
	if !strings.Contains(resp.Entries[0].Payload, "api.github.com:443") || resp.Entries[1].Level != "WARN" {
		t.Fatalf("unexpected TUN log entries: %+v", resp.Entries)
	}

	// Verify /api/core-logs also receives formatted session log output in TUN mode.
	req = httptest.NewRequest(http.MethodGet, "/api/core-logs", nil)
	req.Host = "127.0.0.1:17653"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "api.github.com:443") {
		t.Fatalf("expected /api/core-logs to include TUN logs: %d %s", rec.Code, rec.Body.String())
	}

	session.stopLogCollector()
	select {
	case <-session.logDone:
	case <-time.After(2 * time.Second):
		t.Fatal("TUN log collector did not stop cleanly")
	}
}
