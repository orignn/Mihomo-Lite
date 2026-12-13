package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func tunSelectionTestProcess(t *testing.T, server *httptest.Server) *tunProcess {
	t.Helper()
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())
	return &tunProcess{panelPort: port, panelSecret: "synthetic-selection-token"}
}

func tunSelectionTestWrite(t *testing.T, transport http.RoundTripper, base, group, name string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"name": name})
	r, _ := http.NewRequest("PUT", base+"/proxies/"+url.PathEscape(group), strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer synthetic-selection-token")
	response, err := transport.RoundTrip(r)
	if err != nil {
		t.Errorf("isolated selection request failed: %v", err)
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

func TestTunSelectionsPersistAndIsolate(t *testing.T) {
	a := testApplication(t)
	id := strings.Repeat("a", 64)
	s, err := a.loadTunSelections(profileIdentity{ID: id}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(s.path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("loading absent selections created data")
	}
	var last string
	var calls int
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Name == "invalid" {
			w.WriteHeader(400)
			return
		}
		last = body.Name
		w.WriteHeader(204)
	}))
	defer backend.Close()
	base := &http.Transport{Proxy: nil}
	defer base.CloseIdleConnections()
	transport := s.transport(base, "synthetic-selection-token")
	if code := tunSelectionTestWrite(t, transport, backend.URL, "节点选择", "手动选择"); code != 204 {
		t.Fatalf("write: %d", code)
	}
	reloaded, err := a.loadTunSelections(profileIdentity{ID: id}, nil)
	if err != nil || reloaded.choices["节点选择"] != "手动选择" {
		t.Fatal("acknowledged selection not durable")
	}
	before, _ := os.ReadFile(s.path)
	if code := tunSelectionTestWrite(t, transport, backend.URL, "节点选择", "invalid"); code != 400 {
		t.Fatalf("failed choice: %d", code)
	}
	after, _ := os.ReadFile(s.path)
	if string(before) != string(after) || last != "手动选择" || calls != 2 {
		t.Fatal("rejected selection changed saved state")
	}
	other, err := a.loadTunSelections(profileIdentity{ID: strings.Repeat("b", 64)}, nil)
	if err != nil || len(other.choices) != 0 || other.path == s.path {
		t.Fatal("profiles share selections")
	}
	legacy1, _ := a.loadTunSelections(profileIdentity{}, []byte("synthetic-a"))
	legacy2, _ := a.loadTunSelections(profileIdentity{}, []byte("synthetic-b"))
	if legacy1.path == legacy2.path || legacy1.path == s.path {
		t.Fatal("legacy profile identity not isolated")
	}
	if strings.Contains(string(after), "synthetic-selection-token") {
		t.Fatal("credential persisted")
	}
	s.close()
	r, _ := http.NewRequest("PUT", backend.URL+"/proxies/group", strings.NewReader(`{"name":"DIRECT"}`))
	r.Header.Set("Authorization", "Bearer synthetic-selection-token")
	if response, err := transport.RoundTrip(r); err == nil {
		response.Body.Close()
		t.Fatal("closed session accepted a write")
	}
}

func TestTunSelectionsConcurrentOrder(t *testing.T) {
	a := testApplication(t)
	s, _ := a.loadTunSelections(profileIdentity{ID: strings.Repeat("c", 64)}, nil)
	var mu sync.Mutex
	var last string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		last = body.Name
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer backend.Close()
	base := &http.Transport{Proxy: nil}
	defer base.CloseIdleConnections()
	transport := s.transport(base, "synthetic-selection-token")
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if code := tunSelectionTestWrite(t, transport, backend.URL, "节点选择", fmt.Sprint(i)); code != 204 {
				t.Errorf("concurrent write: %d", code)
			}
		}(i)
	}
	wg.Wait()
	reloaded, err := a.loadTunSelections(profileIdentity{ID: strings.Repeat("c", 64)}, nil)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || reloaded.choices["节点选择"] != last {
		t.Fatal("core and disk ordering diverged")
	}
}

func TestTunSelectionsInvalidRecordsPreserved(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"version":2,"selections":{}}`, `{"version":1,"selections":null}`,
		`{"version":1,"version":1,"selections":{}}`, `{"version":1,"selections":{},"secret":"no"}`,
		`{"version":1,"selections":{"../x":"DIRECT"}}`, `{"version":1,"selections":{"group":""}}`,
		strings.Repeat("x", tunSelectionMaxBytes+1),
	} {
		a := testApplication(t)
		profile := profileIdentity{ID: strings.Repeat("d", 64)}
		s, _ := a.loadTunSelections(profile, nil)
		if err := atomicWrite(s.path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := a.loadTunSelections(profile, nil); err == nil {
			t.Fatal("invalid saved selection accepted")
		}
		after, _ := os.ReadFile(s.path)
		if string(after) != raw {
			t.Fatal("invalid record was overwritten")
		}
	}
	a := testApplication(t)
	if _, err := a.loadTunSelections(profileIdentity{ID: "../../elsewhere"}, nil); err == nil {
		t.Fatal("path used as profile ID")
	}
}

func TestTunSelectionsRestoreValidPairsOnly(t *testing.T) {
	a := testApplication(t)
	s, _ := a.loadTunSelections(profileIdentity{ID: strings.Repeat("e", 64)}, nil)
	s.choices = map[string]string{"节点选择": "手动选择", "手动选择": "REJECT", "removed-group": "DIRECT", "removed-member": "gone", "changed-type": "DIRECT", "manual-urltest": "DIRECT", "manual-fallback": "REJECT"}
	var applied []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !securePanelAuthorization(r, "synthetic-selection-token") {
			w.WriteHeader(401)
			return
		}
		if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/proxies/") {
			responses := map[string]string{
				"节点选择":            `{"type":"Selector","all":["自动选择","手动选择"]}`,
				"手动选择":            `{"type":"Selector","all":["DIRECT","REJECT"]}`,
				"removed-member":  `{"type":"URLTest","all":["DIRECT"]}`,
				"changed-type":    `{"type":"LoadBalance","all":["DIRECT"]}`,
				"manual-urltest":  `{"type":"URLTest","all":["DIRECT"]}`,
				"manual-fallback": `{"type":"Fallback","all":["REJECT"]}`,
			}
			data, ok := responses[strings.TrimPrefix(r.URL.Path, "/proxies/")]
			if !ok {
				w.WriteHeader(404)
				return
			}
			_, _ = io.WriteString(w, data)
			return
		}
		if r.Method != "PUT" || !strings.HasPrefix(r.URL.Path, "/proxies/") {
			t.Error("restore used unsafe endpoint")
			w.WriteHeader(403)
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		applied = append(applied, r.URL.Path+"="+body.Name)
		w.WriteHeader(204)
	}))
	defer backend.Close()
	if err := s.restore(context.Background(), tunSelectionTestProcess(t, backend)); err != nil {
		t.Fatal(err)
	}
	if len(applied) != 4 || len(s.choices) != 4 {
		t.Fatal("did not restore valid selections or retained obsolete pairs")
	}
}

func TestTunSelectionsRestoreRejectsInvalidGroupResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unauthorized", 401, `{}`},
		{"forbidden", 403, `{}`},
		{"server-error", 500, `{}`},
		{"malformed", 200, `{"type":`},
		{"oversized", 200, strings.Repeat(" ", (8<<20)+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testApplication(t)
			s, _ := a.loadTunSelections(profileIdentity{ID: strings.Repeat("a", 64)}, nil)
			if err := s.save("group", "DIRECT"); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(s.path)
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/proxies/group" {
					t.Error("unexpected restore request")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer backend.Close()
			if err := s.restore(context.Background(), tunSelectionTestProcess(t, backend)); err == nil {
				t.Fatal("invalid group response accepted")
			}
			after, _ := os.ReadFile(s.path)
			if string(before) != string(after) || s.choices["group"] != "DIRECT" {
				t.Fatal("failed restore changed saved choices")
			}
		})
	}
}

func TestTunSelectionsWriteFailureReported(t *testing.T) {
	a := testApplication(t)
	s, _ := a.loadTunSelections(profileIdentity{ID: strings.Repeat("f", 64)}, nil)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	s.path = filepath.Join(blocker, "record.json")
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer backend.Close()
	base := &http.Transport{Proxy: nil}
	defer base.CloseIdleConnections()
	if code := tunSelectionTestWrite(t, s.transport(base, "synthetic-selection-token"), backend.URL, "group", "DIRECT"); code != 500 {
		t.Fatalf("unsaved choice falsely acknowledged: %d", code)
	}
	if len(s.choices) != 0 {
		t.Fatal("failed save changed memory")
	}
	sentinel, _ := os.ReadFile(blocker)
	if string(sentinel) != "sentinel" {
		t.Fatal("unsafe write touched blocker")
	}
}

func TestTunSelectionsRestoreFailureStopsFakeBackend(t *testing.T) {
	a, p, _ := connectionPolicyTestApp(t)
	source := []byte("rules: ['MATCH,DIRECT']\n")
	if err := atomicWrite(filepath.Join(a.dataDir, "source.yaml"), source, 0600); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(a.baseDir, "runtime", coreExecutable), []byte("not executable"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := a.loadTunSelections(profileIdentity{}, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.save("group", "DIRECT"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(s.path)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer backend.Close()
	done := make(chan struct{})
	var stops atomic.Int32
	a.tunStart = func(context.Context, string, string, []byte) (*tunProcess, error) {
		process := tunSelectionTestProcess(t, backend)
		process.done = done
		process.result = func() error { return nil }
		process.stop = func() {
			if stops.Add(1) == 1 {
				close(done)
			}
		}
		return process, nil
	}
	if err := a.startTunCore(context.Background()); err == nil || !strings.Contains(err.Error(), "恢复 TUN 节点选择") {
		t.Fatalf("restore failure not surfaced: %v", err)
	}
	if state := a.State(); state.Running || state.HasPanelURL || stops.Load() != 1 {
		t.Fatal("failed restore left a ready session")
	}
	after, _ := os.ReadFile(s.path)
	if string(before) != string(after) {
		t.Fatal("failed restore overwrote previous choices")
	}
	tunLifecycleRequireNoProxyWrites(t, p)
}
