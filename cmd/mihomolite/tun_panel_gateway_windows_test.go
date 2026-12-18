package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"
	"gopkg.in/yaml.v3"
)

func testTunPanelGateway(t *testing.T, handler http.Handler) (*tunPanelGateway, string) {
	t.Helper()
	g, err := newTunPanelGateway()
	if err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewUnstartedServer(handler)
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(g.backendPort)))
	if err != nil {
		g.Close()
		t.Fatal(err)
	}
	backend.Listener.Close()
	backend.Listener = listener
	backend.Start()
	g.corePID.Store(uint32(os.Getpid()))
	t.Cleanup(func() { g.Close(); backend.Close() })
	return g, fmt.Sprintf("http://127.0.0.1:%d", g.port)
}

func tunGatewayRequest(t *testing.T, base, method, path, body, secret string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data)
}

func TestTunPanelGatewayPolicy(t *testing.T) {
	var hits atomic.Int32
	var g *tunPanelGateway
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+g.backendSecret {
			t.Error("backend bearer mismatch")
		}
		if r.URL.Query().Get("token") != "" {
			t.Error("client token forwarded")
		}
		if strings.HasSuffix(r.URL.Path, "/delay") && (r.URL.Query().Get("url") != "https://www.gstatic.com/generate_204" || r.URL.Query().Get("timeout") != "5000" || len(r.URL.Query()) != 2) {
			t.Error("unsafe delay query")
		}
		if r.URL.Path == "/configs" {
			fmt.Fprintf(w, `{"mode":"rule","secret":%q,"external-controller":"hidden"}`, g.backendSecret)
			return
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	for _, path := range []string{"/version", "/configs", "/proxies", "/proxies/test", "/proxies/test/delay?url=http://127.0.0.1/private&timeout=999999&token=attacker", "/group", "/group/test", "/group/test/delay?url=http://127.0.0.1/private&timeout=999999&token=attacker", "/rules", "/connections", "/traffic", "/memory", "/logs"} {
		t.Run(path, func(t *testing.T) {
			status, data := tunGatewayRequest(t, base, "GET", path, "", g.secret)
			if status != 200 || strings.Contains(data, g.backendSecret) {
				t.Fatalf("status %d; secret exposed: %v", status, strings.Contains(data, g.backendSecret))
			}
		})
	}
	before := hits.Load()
	for _, pair := range [][2]string{{"PATCH", "/configs"}, {"PUT", "/configs"}, {"POST", "/restart"}, {"POST", "/upgrade"}, {"PUT", "/providers/proxies/test"}, {"DELETE", "/connections"}, {"DELETE", "/connections/synthetic-id"}, {"GET", "/connections/synthetic-id"}, {"GET", "/group/test/other"}, {"GET", "/proxies/test/other"}, {"GET", "/ui/"}, {"HEAD", "/version"}} {
		status, _ := tunGatewayRequest(t, base, pair[0], pair[1], `{}`, g.secret)
		if status != 403 {
			t.Errorf("%s %s: %d", pair[0], pair[1], status)
		}
	}
	if hits.Load() != before {
		t.Fatal("forbidden request reached backend")
	}
	for _, path := range []string{"/version", "/configs?token=" + g.secret, "/proxies?token=" + g.secret} {
		status, _ := tunGatewayRequest(t, base, "GET", path, "", "")
		if status != 401 {
			t.Errorf("unauthorized %s: %d", path, status)
		}
	}
	for _, path := range []string{"/connections", "/traffic", "/memory", "/logs"} {
		status, _ := tunGatewayRequest(t, base, "GET", path+"?token="+g.secret, "", "")
		if status != 200 {
			t.Errorf("stream token %s: %d", path, status)
		}
	}
	status, _ := tunGatewayRequest(t, base, "GET", "/logs?token="+g.secret+"&token="+g.secret, "", "")
	if status != 401 {
		t.Fatal("duplicate token accepted")
	}
}

func TestTunPanelGatewayStrictSelection(t *testing.T) {
	var hits atomic.Int32
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(204) }))
	for _, body := range []string{`{}`, `null`, `[]`, `{"name":null}`, `{"name":1}`, `{"name":""}`, `{"name":" "}`, `{"name":"a","extra":true}`, `{"name":"a","name":"b"}`, `{"name":"a"} {}`, `{"name":"a\n"}`, `{"name":"` + strings.Repeat("a", 1025) + `"}`, strings.Repeat(" ", 4097)} {
		status, _ := tunGatewayRequest(t, base, "PUT", "/proxies/group", body, g.secret)
		if status != 400 && status != 413 {
			t.Errorf("invalid selection accepted: status=%d", status)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("invalid selection reached backend")
	}
	status, _ := tunGatewayRequest(t, base, "PUT", "/proxies/group", `{"name":"合成节点"}`, g.secret)
	if status != 204 || hits.Load() != 1 {
		t.Fatal("valid selection rejected")
	}
}

func TestTunPanelGatewayConfigureCloseAndReady(t *testing.T) {
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"version":"synthetic"}`)) }))
	if len(g.secret) < 40 || len(g.backendSecret) < 40 || g.secret == g.backendSecret || g.port == g.backendPort {
		t.Fatal("unsafe gateway credentials or ports")
	}
	source := []byte("mode: rule\ntun: {enable: true}\nexternal-controller: 0.0.0.0:9090\nexternal-controller-tls: bad\nexternal-controller-pipe: bad\nexternal-ui: bad\nexternal-ui-url: bad\nsecret: old\n")
	out, err := g.configure(source)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if yaml.Unmarshal(out, &values) != nil {
		t.Fatal("invalid configured YAML")
	}
	if values["secret"] != g.backendSecret || values["external-controller"] != fmt.Sprintf("127.0.0.1:%d", g.backendPort) || values["mode"] != "rule" {
		t.Fatal("configuration mismatch")
	}
	for _, key := range []string{"external-controller-tls", "external-controller-pipe", "external-ui", "external-ui-url"} {
		if _, exists := values[key]; exists {
			t.Errorf("unsafe key %s", key)
		}
	}
	if _, err := g.configure([]byte("[]")); err == nil {
		t.Fatal("accepted nonmapping")
	}
	if !g.ready(context.Background()) {
		t.Fatal("synthetic backend not ready")
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := http.Get(base + "/version"); err == nil {
		t.Fatal("gateway still listening")
	}
}

func TestTunPanelGatewayWebsocketTokenRewrite(t *testing.T) {
	var g *tunPanelGateway
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != g.backendSecret || r.Header.Get("Authorization") != "Bearer "+g.backendSecret {
			t.Error("websocket backend credential mismatch")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	req, _ := http.NewRequest("GET", base+"/logs?token="+g.secret, nil)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 204 {
		t.Fatal(response.StatusCode)
	}
}

// Dial real WebSockets rather than treating an ordinary 204 as upgrade evidence.
func dialTunPanelWebsocket(t *testing.T, base, path, bearer string) *websocket.Conn {
	t.Helper()
	config, err := websocket.NewConfig("ws"+strings.TrimPrefix(base, "http")+path, base)
	if err != nil {
		t.Fatal(err)
	}
	config.Dialer = &net.Dialer{Timeout: 2 * time.Second}
	if bearer != "" {
		config.Header.Set("Authorization", "Bearer "+bearer)
	}
	conn, err := websocket.DialConfig(config)
	if err != nil {
		t.Fatal("WebSocket upgrade failed:", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestTunPanelGatewayConnectionsWebsocket(t *testing.T) {
	var hits atomic.Int32
	var g *tunPanelGateway
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/connections" || r.URL.Query().Get("token") != g.backendSecret || r.Header.Get("Authorization") != "Bearer "+g.backendSecret {
			t.Error("connection stream credential/path mismatch")
		}
		if r.URL.Query().Get("interval") != "100" || len(r.URL.Query()) != 2 || r.Header.Get("Cookie") != "" {
			t.Error("unsafe connection stream options forwarded")
		}
		websocket.Handler(func(ws *websocket.Conn) {
			defer ws.Close()
			_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
			for i := 1; i <= 2; i++ {
				if err := websocket.JSON.Send(ws, map[string]any{"downloadTotal": i, "connections": []any{}}); err != nil {
					return
				}
			}
			// Keep the upgrade alive so Close must revoke it, not just its listener.
			var end string
			_ = websocket.Message.Receive(ws, &end)
		}).ServeHTTP(w, r)
	}))
	for _, headerAuth := range []bool{false, true} {
		bearer, token := "", g.secret
		if headerAuth {
			bearer, token = g.secret, "untrusted-client-token"
		}
		ws := dialTunPanelWebsocket(t, base, "/connections?interval=100&ignored=drop&token="+token, bearer)
		for i := 1; i <= 2; i++ {
			var snapshot struct {
				DownloadTotal int   `json:"downloadTotal"`
				Connections   []any `json:"connections"`
			}
			if err := websocket.JSON.Receive(ws, &snapshot); err != nil || snapshot.DownloadTotal != i || snapshot.Connections == nil {
				t.Fatalf("connection stream snapshot %d: error=%v", i, err)
			}
		}
		if headerAuth {
			if err := g.Close(); err != nil {
				t.Fatal(err)
			}
			var snapshot string
			if err := websocket.Message.Receive(ws, &snapshot); err == nil {
				t.Fatal("closed gateway left connection stream active")
			} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				t.Fatal("connection stream only stopped at client timeout")
			}
		}
		ws.Close()
	}
	if hits.Load() != 2 {
		t.Fatalf("backend hits=%d", hits.Load())
	}
}

func TestTunPanelGatewayConnectionsWebsocketDenials(t *testing.T) {
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("denied upgrade reached backend") }))
	for _, test := range []struct {
		path, bearer string
		status       int
	}{
		{"/connections", "", 401},
		{"/connections?token=wrong", "", 401},
		{"/connections?token=" + g.secret + "&token=" + g.secret, "", 401},
		{"/connections?token=" + g.secret, "wrong", 401},
		{"/connections?token=" + g.secret + "&interval=0", "", 400},
		{"/connections?token=" + g.secret + "&interval=60001", "", 400},
		{"/connections?token=" + g.secret + "&interval=100&interval=200", "", 400},
		{"/connections/synthetic-id", g.secret, 403},
		{"/version", g.secret, 403},
	} {
		req, _ := http.NewRequest("GET", base+test.path, nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		if test.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+test.bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != test.status {
			t.Errorf("upgrade rejection: got %d want %d", resp.StatusCode, test.status)
		}
	}
}

func TestTunPanelGatewayDelayBusy(t *testing.T) {
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("busy request reached backend") }))
	for i := 0; i < 4; i++ {
		g.delaySlots <- struct{}{}
	}
	status, _ := tunGatewayRequest(t, base, "GET", "/proxies/test/delay", "", g.secret)
	if status != 429 {
		t.Fatal(status)
	}
	for i := 0; i < 4; i++ {
		<-g.delaySlots
	}
}

func TestTunPanelGatewayConfigResponseFailClosed(t *testing.T) {
	var g *tunPanelGateway
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"unexpected": g.backendSecret})
	}))
	status, body := tunGatewayRequest(t, base, "GET", "/configs", "", g.secret)
	if status != 502 || strings.Contains(body, g.backendSecret) {
		t.Fatal("credential response did not fail closed")
	}
}

func TestTunPanelGatewayDisableTunInternalOnly(t *testing.T) {
	var seenMethod, seenPath, seenBody, seenAuth string
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seenMethod, seenPath, seenBody, seenAuth = r.Method, r.URL.Path, string(body), r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	// External callers through the public gateway must still be denied PATCH /configs.
	status, _ := tunGatewayRequest(t, base, http.MethodPatch, "/configs", `{"tun":{"enable":false}}`, g.secret)
	if status != http.StatusForbidden {
		t.Fatalf("external PATCH /configs: got %d, want 403", status)
	}
	if seenPath != "" {
		t.Fatalf("external PATCH reached backend: %s %s", seenMethod, seenPath)
	}
	// Internal helper shutdown call reaches the process-owned backend with backendSecret.
	if !g.disableTun(context.Background()) {
		t.Fatal("expected disableTun to succeed against backend")
	}
	if seenMethod != http.MethodPatch || seenPath != "/configs" || seenBody != `{"tun":{"enable":false}}` || seenAuth != "Bearer "+g.backendSecret {
		t.Fatalf("unexpected internal disableTun request: %s %s body=%q auth_match=%v", seenMethod, seenPath, seenBody, seenAuth == "Bearer "+g.backendSecret)
	}
}

func TestTunPanelGatewayCloseConnectionsInternalOnly(t *testing.T) {
	var seenMethod, seenPath, seenAuth string
	g, base := testTunPanelGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMethod, seenPath, seenAuth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	status, _ := tunGatewayRequest(t, base, http.MethodDelete, "/connections", "", g.secret)
	if status != http.StatusForbidden {
		t.Fatalf("external DELETE /connections: got %d, want 403", status)
	}
	if seenPath != "" {
		t.Fatalf("external DELETE /connections reached backend: %s %s", seenMethod, seenPath)
	}
	if !g.closeConnections(context.Background()) {
		t.Fatal("expected closeConnections to succeed against backend")
	}
	if seenMethod != http.MethodDelete || seenPath != "/connections" || seenAuth != "Bearer "+g.backendSecret {
		t.Fatalf("unexpected internal closeConnections request: %s %s auth_match=%v", seenMethod, seenPath, seenAuth == "Bearer "+g.backendSecret)
	}
}
