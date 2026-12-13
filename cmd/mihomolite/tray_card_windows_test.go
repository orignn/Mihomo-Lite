//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestTrayCardSessionUsesPrivateFragment(t *testing.T) {
	const host = "127.0.0.1:17083"
	first, err := newTrayCardSession(host)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newTrayCardSession(host)
	if err != nil {
		t.Fatal(err)
	}
	if first.key == second.key || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(first.key) ||
		first.pageURL() != "http://"+host+"/tray#"+first.key || first.window.Load() != 0 {
		t.Fatal("fresh session did not create a distinct, fragment-only capability and empty window handle")
	}
}

func TestTrayCardRoutesAreEmbeddedAndContainNoCapability(t *testing.T) {
	a := httpTestApplication(t)
	session, err := newTrayCardSession("127.0.0.1:17653")
	if err != nil {
		t.Fatal(err)
	}
	a.trayCard = session
	routes := a.Routes()
	for _, tc := range []struct{ path, mime, marker string }{
		{"/tray", "text/html; charset=utf-8", `src="/tray.js"`},
		{"/tray.js", "text/javascript; charset=utf-8", "/api/tray/action"},
		{"/api/state", "application/json; charset=utf-8", `"trayAppearanceAvailable":true`},
		{"/", "text/html; charset=utf-8", `id="themeToggle"`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://"+session.host+tc.path, nil)
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			header := w.Header()
			if w.Code != http.StatusOK || header.Get("Content-Type") != tc.mime || header.Get("Cache-Control") != "no-store" ||
				header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Body.String(), tc.marker) {
				t.Fatalf("unexpected %s response: status=%d", tc.path, w.Code)
			}
			if strings.Contains(w.Body.String(), session.key) {
				t.Fatalf("response body exposed the tray capability for %s", tc.path)
			}
			for _, values := range header {
				for _, value := range values {
					if strings.Contains(value, session.key) {
						t.Fatalf("response header exposed the tray capability for %s", tc.path)
					}
				}
			}
			if tc.path == "/tray" {
				csp := header.Get("Content-Security-Policy")
				if header.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(csp, "default-src 'none';") ||
					!strings.Contains(csp, "script-src 'self';") || !strings.Contains(csp, "style-src 'unsafe-inline';") ||
					!strings.Contains(csp, "connect-src 'self';") || !strings.Contains(csp, "frame-ancestors 'none'") ||
					!regexp.MustCompile(`<script[^>]*src="/tray\.js"[^>]*>\s*</script>`).MatchString(w.Body.String()) || strings.Count(w.Body.String(), "<script") != 1 {
					t.Fatal("expected strict card CSP and only the separate same-origin script")
				}
			}
		})
	}
}

func TestTrayCardMethodRouting(t *testing.T) {
	routes := httpTestApplication(t).Routes()
	for _, tc := range []struct{ method, path, allow string }{
		{http.MethodPost, "/tray", "GET, HEAD"},
		{http.MethodPost, "/tray.js", "GET, HEAD"},
		{http.MethodGet, "/api/tray/action", "POST"},
		{http.MethodPut, "/api/tray/action", "POST"},
		{http.MethodOptions, "/api/tray/action", "POST"},
		{http.MethodGet, "/api/tray/appearance", "PUT"},
		{http.MethodPost, "/api/tray/appearance", "PUT"},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "http://127.0.0.1:17653"+tc.path, nil)
			r.Header.Set("X-Mihomo-Lite", "1")
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != tc.allow {
				t.Fatalf("status=%d Allow=%q, want 405 and %q", w.Code, w.Header().Get("Allow"), tc.allow)
			}
		})
	}
}

func TestTrayCardActionGuardAndDispatch(t *testing.T) {
	a := httpTestApplication(t)
	session, err := newTrayCardSession("127.0.0.1:17653")
	if err != nil {
		t.Fatal(err)
	}
	a.trayCard = session
	var invoked []string
	session.invoke = func(action string) error {
		invoked = append(invoked, action)
		if action == "open-panel" {
			return errors.New("节点面板未就绪")
		}
		return nil
	}
	routes := a.Routes()
	for _, tc := range []struct {
		name, host, origin, marker, key, mime, body string
		extraKey                                    bool
		want, calls                                 int
	}{
		{name: "regular local browser", origin: "http://" + session.host, marker: "1", want: 403},
		{name: "wrong key", marker: "1", key: strings.Repeat("0", 64), want: 403},
		{name: "multiple key headers", marker: "1", key: session.key, extraKey: true, want: 403},
		{name: "missing mutation marker", key: session.key, want: 403},
		{name: "foreign origin", origin: "https://example.invalid", marker: "1", key: session.key, want: 403},
		{name: "loopback alias", host: "localhost:17653", marker: "1", key: session.key, want: 403},
		{name: "wrong content type", marker: "1", key: session.key, mime: "text/plain", want: 415},
		{name: "unknown command", marker: "1", key: session.key, body: `{"action":"open-file"}`, want: 400},
		{name: "retired desktop action", marker: "1", key: session.key, body: `{"action":"toggle-console"}`, want: 400},
		{name: "extra field", marker: "1", key: session.key, body: `{"action":"open-panel","url":"example.invalid"}`, want: 400},
		{name: "duplicate action", marker: "1", key: session.key, body: `{"action":"hide","action":"quit"}`, want: 400},
		{name: "trailing body", marker: "1", key: session.key, body: `{"action":"quit"} {}`, want: 400},
		{name: "oversized body", marker: "1", key: session.key, body: `{"action":"quit"}` + strings.Repeat(" ", 260), want: 400},
		{name: "panel not ready", origin: "http://" + session.host, marker: "1", key: session.key, body: `{"action":"open-panel"}`, want: 409, calls: 1},
		{name: "authorized quit", origin: "http://" + session.host, marker: "1", key: session.key, body: `{"action":"quit"}`, want: 204, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.host == "" {
				tc.host = session.host
			}
			if tc.mime == "" {
				tc.mime = "application/json"
			}
			if tc.body == "" {
				tc.body = `{"action":"quit"}`
			}
			invoked = nil
			r := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/api/tray/action", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.mime)
			r.Header.Set("X-Mihomo-Lite", tc.marker)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.key != "" {
				r.Header.Set("X-Mihomo-Tray", tc.key)
			}
			if tc.extraKey {
				r.Header.Add("X-Mihomo-Tray", tc.key)
			}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			if w.Code != tc.want || len(invoked) != tc.calls {
				t.Fatalf("status=%d want=%d, invoked=%v, body=%s", w.Code, tc.want, invoked, w.Body.String())
			}
			if tc.want == 204 && (w.Body.Len() != 0 || invoked[0] != "quit") {
				t.Fatal("quit was not dispatched as the only action")
			}
		})
	}
}

func TestTrayCardAppearanceRejectsInvalidOrUntrustedRequests(t *testing.T) {
	a := httpTestApplication(t)
	const host = "127.0.0.1:17653"
	a.trayCard = &trayCardSession{host: host}
	routes := a.Routes()
	for _, tc := range []struct {
		name, body, origin string
		mime               string
		noMarker           bool
		want               int
	}{
		{name: "missing mutation marker", noMarker: true, want: http.StatusForbidden},
		{name: "foreign origin", origin: "https://example.invalid", want: http.StatusForbidden},
		{name: "wrong content type", mime: "text/plain", want: http.StatusUnsupportedMediaType},
		{name: "missing appearance", body: `{}`},
		{name: "unknown appearance", body: `{"appearance":"auto"}`},
		{name: "not normalized", body: `{"appearance":"Dark"}`},
		{name: "null appearance", body: `{"appearance":null}`},
		{name: "non-string appearance", body: `{"appearance":true}`},
		{name: "null initialize", body: `{"appearance":"light","initialize":null}`},
		{name: "non-boolean initialize", body: `{"appearance":"light","initialize":"true"}`},
		{name: "extra field", body: `{"appearance":"light","action":"quit"}`},
		{name: "duplicate appearance", body: `{"appearance":"light","appearance":"dark"}`},
		{name: "duplicate initialize", body: `{"appearance":"light","initialize":true,"initialize":false}`},
		{name: "trailing data", body: `{"appearance":"dark"} null`},
		{name: "non-object body", body: `[{"appearance":"dark"}]`},
		{name: "oversized body", body: `{"appearance":"dark"}` + strings.Repeat(" ", 256)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.body == "" {
				tc.body = `{"appearance":"dark"}`
			}
			if tc.mime == "" {
				tc.mime = "application/json"
			}
			if tc.want == 0 {
				tc.want = http.StatusBadRequest
			}
			r := httptest.NewRequest(http.MethodPut, "http://"+host+"/api/tray/appearance", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", tc.mime)
			if !tc.noMarker {
				r.Header.Set("X-Mihomo-Lite", "1")
			}
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			routes.ServeHTTP(w, r)
			if w.Code != tc.want || a.State().TrayAppearance != "" || a.events.generation != 0 {
				t.Fatalf("status=%d want=%d; rejected requests must not change or publish appearance", w.Code, tc.want)
			}
		})
	}
}

func TestTrayCardAppearanceIsSessionOnly(t *testing.T) {
	const url = "http://127.0.0.1:17653"
	put := func(handler http.Handler, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, url+"/api/tray/appearance", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		r.Header.Set("X-Mihomo-Lite", "1")
		r.Header.Set("Origin", url)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	state := func(handler http.Handler) map[string]json.RawMessage {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url+"/api/state", nil))
		var snapshot map[string]json.RawMessage
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil {
			t.Fatalf("could not read state: status=%d", w.Code)
		}
		return snapshot
	}

	fallback := httpTestApplication(t).Routes()
	snapshot := state(fallback)
	if snapshot["trayAppearanceAvailable"] != nil || snapshot["trayAppearance"] != nil {
		t.Fatal("native fallback advertised a tray preference")
	}
	if w := put(fallback, `{"appearance":"dark"}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no card session: status=%d, want 503", w.Code)
	}

	a := httpTestApplication(t)
	a.trayCard = &trayCardSession{host: "127.0.0.1:17653", invoke: func(string) error {
		t.Fatal("appearance must not dispatch a desktop action")
		return nil
	}}
	routes := a.Routes()
	snapshot = state(routes)
	if string(snapshot["trayAppearanceAvailable"]) != "true" || snapshot["trayAppearance"] != nil {
		t.Fatal("available card should advertise support without setting a fresh preference")
	}
	for _, tc := range []struct {
		name, body, appearance string
		generation             uint64
	}{
		{"initial seed", `{"appearance":"dark", "initialize": true }`, "dark", 1},
		{"later seed is ignored", `{"appearance":"light","initialize":true}`, "dark", 1},
		{"explicit system", `{"appearance":"system"}`, "system", 2},
		{"stale seed cannot override explicit system", `{"appearance":"dark","initialize":true}`, "system", 2},
		{"false initialize is an explicit update", `{"appearance":"light","initialize":false}`, "light", 3},
		{"unchanged preference does not publish", `{"appearance":"light"}`, "light", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := put(routes, tc.body)
			if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
				t.Fatalf("expected empty 204 without a tray key, got %d %s", w.Code, w.Body.String())
			}
			var got string
			if err := json.Unmarshal(state(routes)["trayAppearance"], &got); err != nil || got != tc.appearance {
				t.Fatalf("snapshot appearance=%q want=%q (error %v)", got, tc.appearance, err)
			}
			if a.events.generation != tc.generation || a.events.latest.TrayAppearance != tc.appearance {
				t.Fatal("appearance changes should broadcast one current snapshot, with no events for no-op writes")
			}
		})
	}
	if _, err := os.Stat(filepath.Join(a.baseDir, "launcher.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tray appearance should not create application settings: %v", err)
	}
}
