package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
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
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestParseSignedTunReceiptAllowsHistoricalCoreHashAndCompareVersions(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	priorCore := strings.Repeat("a", 64)
	if priorCore == tunCoreSHA256 {
		priorCore = strings.Repeat("b", 64)
	}
	payload, err := json.Marshal(tunReleaseManifest{
		Schema:   1,
		Version:  "0.6.57",
		Platform: "windows-amd64",
		Files: []tunReleaseFile{
			{Name: "MihomoLite.exe", Size: 100, SHA256: strings.Repeat("1", 64)},
			{Name: "mihomo.exe", Size: 200, SHA256: priorCore},
			{Name: "MihomoLite-TUN-Setup.exe", Size: 300, SHA256: strings.Repeat("3", 64)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	sig := ed25519.Sign(priv, append([]byte(tunReleaseDomain), payload...))

	// New bundle parser must still reject mismatched core hash.
	if _, err := parseSignedTunRelease(payload, sig, pub); !errors.Is(err, errTunReleaseTrust) {
		t.Fatalf("parseSignedTunRelease should reject non-current core digest, got %v", err)
	}
	// Historical receipt parser must accept valid signed receipt with prior core hash.
	got, err := parseSignedTunReceipt(payload, sig, pub)
	if err != nil || got.Version != "0.6.57" {
		t.Fatalf("parseSignedTunReceipt failed: got=%+v err=%v", got, err)
	}

	// compareTunVersions must consider major version.
	if compareTunVersions("1.0.0", "0.6.58") <= 0 {
		t.Fatal("expected 1.0.0 > 0.6.58")
	}
	if compareTunVersions("0.6.58", "0.6.58") != 0 {
		t.Fatal("expected equal versions to compare 0")
	}
	if compareTunVersions("0.6.57", "0.6.58") >= 0 {
		t.Fatal("expected 0.6.57 < 0.6.58")
	}
}

func TestProfileTransactionSlotRecoversCrashedTempFiles(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	a := &Application{
		baseDir: dir,
		dataDir: dataDir,
		config:  &Settings{ConfigName: "Initial", APISecret: "s"},
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		events:  NewEventHub(),
		proxy:   httpTestProxy{},
	}
	if err := a.commitProfileFiles([]backupFileChange{{Path: "source.yaml", Content: []byte("v1\n")}}); err != nil {
		t.Fatalf("initial commit failed: %v", err)
	}
	slot := filepath.Join(dataDir, "backup-import-recovery", profileTransactionSlotName)
	for _, leftover := range []string{
		filepath.Join(slot, ".tmp-crash-root"),
		filepath.Join(slot, "files", ".tmp-crash-files"),
		filepath.Join(slot, "files", "profiles", ".tmp-crash-profiles"),
	} {
		if err := os.MkdirAll(filepath.Dir(leftover), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(leftover, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Subsequent commit must clean crashed .tmp-* leftovers and succeed.
	if err := a.commitProfileFiles([]backupFileChange{{Path: "source.yaml", Content: []byte("v2\n")}}); err != nil {
		t.Fatalf("commit after crashed .tmp-* leftover failed: %v", err)
	}

	// If journal is in "prepared" state, slot must NOT be reused or cleaned.
	preparedJournal := filepath.Join(slot, "journal.json")
	raw, err := os.ReadFile(preparedJournal)
	if err != nil {
		t.Fatal(err)
	}
	var j map[string]any
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatal(err)
	}
	j["state"] = "prepared"
	mutated, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(preparedJournal, mutated, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slot, ".tmp-keep-me"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.commitProfileFiles([]backupFileChange{{Path: "source.yaml", Content: []byte("v3\n")}}); !errors.Is(err, errBackupCommit) {
		t.Fatalf("expected errBackupCommit for prepared slot, got %v", err)
	}
	if !fileExists(filepath.Join(slot, ".tmp-keep-me")) {
		t.Fatal("prepared slot temp file must not be removed")
	}
}

type raceProxyBackend struct {
	reads   int
	current proxySnapshot
	raced   proxySnapshot
	writes  int
}

func (b *raceProxyBackend) Read() (proxySnapshot, error) {
	b.reads++
	if b.reads >= 2 {
		return b.raced, nil
	}
	return b.current, nil
}
func (b *raceProxyBackend) Write(s proxySnapshot) error  { b.writes++; return nil }
func (b *raceProxyBackend) Apply(_, _ string) error      { return nil }

func TestWindowsProxyEnableRaceRollsBackPreparedState(t *testing.T) {
	dataDir := t.TempDir()
	backend := &raceProxyBackend{
		current: proxySnapshot{enabled: 0},
		raced:   proxySnapshot{enabled: 1, server: "127.0.0.1:9999"},
	}
	p := NewWindowsProxy()
	p.backend = backend
	if err := p.InitializeRecovery(dataDir); err != nil {
		t.Fatal(err)
	}
	err := p.Enable("127.0.0.1:7890", windowsProxyBypass)
	if !errors.Is(err, errProxyOwnership) {
		t.Fatalf("expected errProxyOwnership on race, got %v", err)
	}
	if backend.writes != 0 {
		t.Fatalf("expected 0 writes on race, got %d", backend.writes)
	}
	if p.original != nil || p.owned != nil || p.record != nil {
		t.Fatalf("expected in-memory proxy state rolled back, got original=%v owned=%v record=%v", p.original, p.owned, p.record)
	}
	if fileExists(filepath.Join(dataDir, proxyRecoveryFile)) {
		t.Fatal("expected prepared recovery file to be removed after pre-write race")
	}
}

func TestRequestConnectRejectsWhileCoreRunningWithoutCorruptingPolicy(t *testing.T) {
	session := &coreSession{ready: true}
	a := &Application{
		dataDir: t.TempDir(),
		config:  &Settings{ConnectionPolicy: ConnectionPolicy{CrashReconnect: true}},
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		events:  NewEventHub(),
		proxy:   httpTestProxy{},
		core:    session,
	}
	a.connectionPolicy.wanted = true
	a.connectionPolicy.generation = 7
	a.connectionPolicy.readySession = session
	a.connectionPolicy.readyAt = time.Now()

	if err := a.requestConnect(); err == nil {
		t.Fatal("expected requestConnect to fail while core is already running")
	}
	if a.connectionPolicy.generation != 7 || a.connectionPolicy.readySession != session || a.connectionPolicy.exhausted {
		t.Fatalf("healthy connectionPolicy corrupted: %+v", a.connectionPolicy)
	}
	if a.connectionError != "" {
		t.Fatalf("expected empty connectionError, got %q", a.connectionError)
	}
}

type failingWriter struct{ calls int }

func (f *failingWriter) Write(p []byte) (int, error) {
	f.calls++
	return 0, errors.New("disk full")
}

func TestBestEffortCoreLogWriterSurvivesDiskFailure(t *testing.T) {
	fw := &failingWriter{}
	w := bestEffortCoreWriter{dst: fw}
	n, err := w.Write([]byte("line 1\n"))
	if err != nil || n != len("line 1\n") {
		t.Fatalf("bestEffortCoreWriter returned (%d, %v), want (%d, nil)", n, err, len("line 1\n"))
	}
	if fw.calls != 1 {
		t.Fatalf("expected underlying writer to be invoked once, got %d", fw.calls)
	}
}

func TestSwitchAndRenameProfileTransactional(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	profilesDir := filepath.Join(dataDir, "profiles")
	if err := os.MkdirAll(profilesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	yamlA := []byte("proxies: [{name: A, type: ss, server: 127.0.0.1, port: 443, cipher: aes-128-gcm, password: p}]\nrules: ['MATCH,DIRECT']\n")
	yamlB := []byte("proxies: [{name: B, type: ss, server: 127.0.0.1, port: 444, cipher: aes-128-gcm, password: p}]\nrules: ['MATCH,DIRECT']\n")
	id1, id2 := newProfileID(yamlA), newProfileID(yamlB)
	if err := os.WriteFile(filepath.Join(profilesDir, id1+".yaml"), yamlA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, id2+".yaml"), yamlB, 0o600); err != nil {
		t.Fatal(err)
	}
	a := &Application{
		baseDir: dir,
		dataDir: dataDir,
		config:  &Settings{Listen: "127.0.0.1:17653", ConfigName: "One", APISecret: "s"},
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		events:  NewEventHub(),
		proxy:   httpTestProxy{},
	}
	store := profileStore{
		ActiveID: id1,
		Profiles: []Profile{
			{ID: id1, Name: "One", Source: "local", Size: int64(len(yamlA))},
			{ID: id2, Name: "Two", Source: "local", Size: int64(len(yamlB))},
		},
	}
	if err := a.saveProfileStore(store); err != nil {
		t.Fatal(err)
	}
	if err := a.switchProfile(id2); err != nil {
		t.Fatalf("switchProfile failed: %v", err)
	}
	if a.config.ConfigName != "Two" {
		t.Fatalf("ConfigName = %q, want Two", a.config.ConfigName)
	}
	src, err := os.ReadFile(filepath.Join(dataDir, "source.yaml"))
	if err != nil || string(src) != string(yamlB) {
		t.Fatalf("source.yaml not updated atomically")
	}
	if err := a.renameProfile(id2, "TwoRenamed"); err != nil {
		t.Fatalf("renameProfile failed: %v", err)
	}
	if a.config.ConfigName != "TwoRenamed" {
		t.Fatalf("ConfigName after rename = %q, want TwoRenamed", a.config.ConfigName)
	}
}

func TestEnsureUnifiedProxyRegexBudget(t *testing.T) {
	manyPatterns := strings.Repeat("a`", unifiedRegexMaxPatterns+1) + "b"
	raw := "proxies: [{name: N1, type: ss, server: 127.0.0.1, port: 443, cipher: aes-128-gcm, password: p}]\n" +
		"proxy-groups: [{name: G1, type: select, include-all: true, filter: " + strconv.Quote(manyPatterns) + "}]\n" +
		"rules: ['MATCH,DIRECT']\n"
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	if err := ensureUnifiedProxy(doc.Content[0]); err == nil {
		t.Fatal("expected ensureUnifiedProxy to reject excessive filter patterns")
	}
}

func TestTunPanelGatewayReleasesClosedHijackedConnections(t *testing.T) {
	upgraded := make(chan struct{})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		c, _, err := hj.Hijack()
		if err != nil {
			return
		}
		_, _ = c.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))
		close(upgraded)
		_, _ = io.Copy(io.Discard, c)
		_ = c.Close()
	}))
	defer backend.Close()
	bu, _ := url.Parse(backend.URL)

	gw, err := newTunPanelGateway()
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	gw.transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", bu.Host)
	}

	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(gw.port), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = conn.Write([]byte("GET /traffic?token=" + gw.secret + " HTTP/1.1\r\nHost: 127.0.0.1:" + strconv.Itoa(gw.port) + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"))
	select {
	case <-upgraded:
	case <-time.After(2 * time.Second):
		_ = conn.Close()
		t.Fatal("timed out waiting for gateway websocket upgrade")
	}
	_ = conn.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		gw.tracker.mu.Lock()
		n := len(gw.tracker.conns)
		gw.tracker.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	gw.tracker.mu.Lock()
	remaining := len(gw.tracker.conns)
	gw.tracker.mu.Unlock()
	t.Fatalf("expected closed hijacked connection to be released from tracker, still tracking %d", remaining)
}

func TestTunPanelUIHandlerCaseInsensitiveBlocksSW(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html><head></head><body>ok</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sw.js"), []byte("self.addEventListener('fetch',()=>{})"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "registerSW.js"), []byte("navigator.serviceWorker.register('/sw.js')"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := tunPanelUIHandler(dir)
	if err != nil {
		t.Fatal(err)
	}

	recSW := httptest.NewRecorder()
	h.ServeHTTP(recSW, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/SW.JS", nil))
	if recSW.Code != http.StatusGone {
		t.Fatalf("GET /SW.JS status = %d, want 410", recSW.Code)
	}
	recReg := httptest.NewRecorder()
	h.ServeHTTP(recReg, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/RegisterSW.JS", nil))
	if recReg.Code != http.StatusOK || strings.Contains(recReg.Body.String(), "serviceWorker.register") {
		t.Fatalf("GET /RegisterSW.JS bypassed stub: status=%d body=%q", recReg.Code, recReg.Body.String())
	}
	recIdx := httptest.NewRecorder()
	h.ServeHTTP(recIdx, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/INDEX.HTML", nil))
	if recIdx.Code != http.StatusOK || !strings.Contains(recIdx.Body.String(), "mihomolite-tun-session") {
		t.Fatalf("GET /INDEX.HTML missed bootstrap injection: status=%d", recIdx.Code)
	}
}

func TestVMessConflictingNetworkKeysRejectedAndTemplateDeterministic(t *testing.T) {
	// Conflicting "net" and "network" in VMess JSON must fail closed.
	vmessJSON := `{"v":"2","ps":"test","add":"1.1.1.1","port":"443","id":"11111111-1111-1111-1111-111111111111","aid":"0","net":"tcp","network":"ws","type":"none"}`
	encoded := "vmess://" + strings.TrimRight(encodeBase64Std(vmessJSON), "=")
	if _, err := parseShareLink(encoded); err == nil {
		t.Fatal("expected VMess JSON with conflicting net/network keys to be rejected")
	}

	// mergeShareLinkWithTemplate fallback node list must be deterministic (sorted).
	base := []byte("proxies:\n  - {name: Z-Node, type: ss}\n  - {name: A-Node, type: ss}\n  - {name: M-Node, type: ss}\n")
	tmpl := []byte("proxies: []\nproxy-groups:\n  - name: G\n    type: select\n    proxies: [OLD-GONE]\nrules: ['MATCH,G']\n")
	first, err := mergeShareLinkWithTemplate(base, tmpl)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		next, err := mergeShareLinkWithTemplate(base, tmpl)
		if err != nil {
			t.Fatal(err)
		}
		if string(next) != string(first) {
			t.Fatal("mergeShareLinkWithTemplate output was non-deterministic")
		}
	}
}

func encodeBase64Std(s string) string {
	const table = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	b := []byte(s)
	var out strings.Builder
	for i := 0; i < len(b); i += 3 {
		var n uint32
		rem := len(b) - i
		n |= uint32(b[i]) << 16
		if rem > 1 {
			n |= uint32(b[i+1]) << 8
		}
		if rem > 2 {
			n |= uint32(b[i+2])
		}
		out.WriteByte(table[(n>>18)&63])
		out.WriteByte(table[(n>>12)&63])
		if rem > 1 {
			out.WriteByte(table[(n>>6)&63])
		} else {
			out.WriteByte('=')
		}
		if rem > 2 {
			out.WriteByte(table[n&63])
		} else {
			out.WriteByte('=')
		}
	}
	return out.String()
}
