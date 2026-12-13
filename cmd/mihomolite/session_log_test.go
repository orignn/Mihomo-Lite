package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests do not run in parallel: time.Local is process-wide, and the
// injected UTC clock must still use the host's configured local time zone.
func sessionLogTestLocation(t *testing.T) {
	t.Helper()
	previous := time.Local
	time.Local = time.FixedZone("session-test", 8*3600)
	t.Cleanup(func() { time.Local = previous })
}

func TestSessionLogLocalReadableNames(t *testing.T) {
	sessionLogTestLocation(t)
	logs := newSessionLogSet(t.TempDir())
	logs.now = func() time.Time { return time.Date(2026, 12, 4, 16, 53, 49, 567883900, time.UTC) }
	for _, kind := range []string{"launcher", "mihomo"} {
		session, err := logs.start(kind)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := filepath.Base(session.path), kind+"-2026-12-05_00-53-49.log"; got != want {
			t.Fatalf("local filename=%q, want %q", got, want)
		}
		logs.stop(session)
		second, err := logs.start(kind)
		if err != nil {
			t.Fatal(err)
		}
		logs.stop(second)
		if got, want := filepath.Base(second.path), kind+"-2026-12-05_00-53-49-001.log"; got != want {
			t.Fatalf("same-second filename=%q, want %q", got, want)
		}
	}
}

func TestSessionLogCollisionFailureAndNil(t *testing.T) {
	sessionLogTestLocation(t)
	dir := filepath.Join(t.TempDir(), "new", "logs")
	logs := newSessionLogSet(dir)
	stamp := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	logs.now = func() time.Time { return stamp }
	first, err := logs.start("mihomo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := logs.start("mihomo"); err == nil {
		t.Fatal("parallel session accepted")
	}
	_, _ = first.current.Write([]byte("keep previous diagnostics"))
	logs.stop(first)
	// A conflicting numbered slot must not be adopted by the next session.
	blocked := filepath.Join(dir, "mihomo-2026-12-03_08-00-00-001.log.1")
	if err := os.WriteFile(blocked, []byte("keep slot"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := logs.start("mihomo")
	if err != nil {
		t.Fatal(err)
	}
	logs.stop(second)
	if filepath.Base(second.path) != "mihomo-2026-12-03_08-00-00-002.log" {
		t.Fatal("filename collision did not retry exclusively")
	}
	for i := 3; i < 128; i++ {
		path := filepath.Join(dir, fmt.Sprintf("mihomo-2026-12-03_08-00-00-%03d.log", i))
		if err := os.WriteFile(path, []byte("keep collision"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := logs.start("mihomo"); err == nil {
		t.Fatal("unbounded collision loop")
	}
	if logs.path("mihomo") != second.path {
		t.Fatal("failed start replaced previous diagnostics")
	}
	if got, _ := os.ReadFile(first.path); string(got) != "keep previous diagnostics" {
		t.Fatal("collision truncated old session")
	}
	if got, _ := os.ReadFile(blocked); string(got) != "keep slot" {
		t.Fatal("collision truncated numbered slot")
	}
	if _, err := logs.start("../unsafe"); err == nil {
		t.Fatal("unsafe kind accepted")
	}
	var missing *sessionLogSet
	if text, err := missing.tail("mihomo"); text != "" || err != nil {
		t.Fatal("nil tail")
	}
	missing.stop(nil)
	bad := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(bad, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newSessionLogSet(bad).start("mihomo"); err == nil {
		t.Fatal("unwritable directory accepted")
	}
}

func TestSessionLogSuffixAndRotationSlotConflicts(t *testing.T) {
	sessionLogTestLocation(t)
	for _, slot := range []string{".1", ".2", ".3"} {
		t.Run(slot, func(t *testing.T) {
			dir := t.TempDir()
			logs := newSessionLogSet(dir)
			logs.now = func() time.Time { return time.Date(2026, 12, 4, 16, 53, 49, 0, time.UTC) }
			stem := "mihomo-2026-12-05_00-53-49"
			preserved := []string{stem + ".log" + slot, stem + "-001.log", stem + "-002.log" + slot}
			for _, name := range preserved {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
					t.Fatal(err)
				}
			}
			session, err := logs.start("mihomo")
			if err != nil {
				t.Fatal(err)
			}
			defer logs.stop(session)
			if got := filepath.Base(session.path); got != stem+"-003.log" {
				t.Fatalf("conflicts not skipped: %q", got)
			}
			// Exercise the actual session writer's rotation under the suffixed name.
			session.current.maxBytes = 8
			if _, err := session.current.Write([]byte("123456789")); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile(session.path + ".1"); err != nil || string(got) != "12345678" {
				t.Fatalf("rotation=%q %v", got, err)
			}
			if text, file, err := logs.snapshot("mihomo"); err != nil || text != "9" || file != stem+"-003.log" {
				t.Fatalf("snapshot=%q %q %v", text, file, err)
			}
			for _, name := range preserved {
				if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != name {
					t.Fatalf("old slot changed: %q %q %v", name, got, err)
				}
			}
			for _, name := range []string{stem + ".log", stem + "-002.log"} {
				if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("rejected candidate created: %s %v", name, err)
				}
			}
		})
	}
}

func TestSessionLogSameSecondConcurrentAllocations(t *testing.T) {
	sessionLogTestLocation(t)
	dir := t.TempDir()
	const count = 24
	var wg, ready sync.WaitGroup
	paths := make(chan string, count)
	errs := make(chan error, count)
	start := make(chan struct{})
	release := make(chan struct{})
	defer func() { close(release); wg.Wait() }()
	ready.Add(count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			logs := newSessionLogSet(dir)
			logs.now = func() time.Time { return time.Date(2026, 12, 4, 16, 53, 49, 567883900, time.UTC) }
			<-start
			session, err := logs.start("mihomo")
			if err != nil {
				errs <- err
				ready.Done()
				return
			}
			defer logs.stop(session)
			name := filepath.Base(session.path)
			if _, err := session.current.Write([]byte(name)); err != nil {
				errs <- err
				ready.Done()
				return
			}
			paths <- session.path
			ready.Done()
			// Keep all live writers open until their exclusive paths are checked.
			// Completed sessions are separately subject to five-session retention.
			<-release
		}()
	}
	close(start)
	ready.Wait()
	close(paths)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	seen := make(map[string]bool)
	for path := range paths {
		if seen[path] {
			t.Fatalf("non-exclusive session path: %s", path)
		}
		seen[path] = true
		if got, err := os.ReadFile(path); err != nil || string(got) != filepath.Base(path) {
			t.Fatalf("concurrent file overwritten: %q %v", got, err)
		}
	}
	if len(seen) != count {
		t.Fatalf("allocated %d sessions, want %d", len(seen), count)
	}
	for i := 0; i < count; i++ {
		name := "mihomo-2026-12-05_00-53-49"
		if i > 0 {
			name += fmt.Sprintf("-%03d", i)
		}
		if !seen[filepath.Join(dir, name+".log")] {
			t.Fatalf("missing stable suffix: %s", name)
		}
	}
}

func TestSessionLogFailedStartKeepsSnapshot(t *testing.T) {
	logs := newSessionLogSet(t.TempDir())
	session, err := logs.start("mihomo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := session.current.Write([]byte("previous diagnostics")); err != nil {
		t.Fatal(err)
	}
	logs.stop(session)
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	logs.dir = blocked
	if _, err := logs.start("mihomo"); err == nil {
		t.Fatal("directory failure accepted")
	}
	if text, file, err := logs.snapshot("mihomo"); err != nil || text != "previous diagnostics" || file != filepath.Base(session.path) {
		t.Fatalf("failed start replaced snapshot: %q %q %v", text, file, err)
	}
	if got, err := os.ReadFile(blocked); err != nil || string(got) != "keep" {
		t.Fatalf("blocked path changed: %q %v", got, err)
	}
	if _, err := newSessionLogSet("").start("launcher"); err == nil {
		t.Fatal("missing directory accepted")
	}
	var missing *sessionLogSet
	if _, err := missing.start("mihomo"); err == nil {
		t.Fatal("nil start accepted")
	}
}

func TestSessionLogAPICurrentConnectionAndLauncher(t *testing.T) {
	app := &Application{logsDir: filepath.Join(t.TempDir(), "logs"), logStore: NewLogStore(20)}
	logs := app.sessionLogs()
	read := func() map[string]string {
		t.Helper()
		w := httptest.NewRecorder()
		app.handleCoreLogs(w, httptest.NewRequest("GET", "/api/core-logs", nil))
		var body map[string]string
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("invalid log response: %d", w.Code)
		}
		return body
	}
	if body := read(); body["text"] != "" || body["file"] != "" {
		t.Fatal("no connection must not fall back to an old log")
	}
	writer, launcher, err := logs.launcherWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer logs.stop(launcher)
	if err := writeLogHeader(writer, "Launcher", time.Now()); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(multiHandler{handlers: []slog.Handler{app.logStore, newPrettyFileHandler(writer, nil)}})
	logger.Warn("synthetic launcher entry", "pid", 42)
	w := httptest.NewRecorder()
	app.handleLogs(w, httptest.NewRequest("GET", "/api/logs", nil))
	var legacy []LogEntry
	if w.Code != 200 || w.Header().Get("X-Mihomo-Log-Session") != filepath.Base(launcher.path) ||
		json.Unmarshal(w.Body.Bytes(), &legacy) != nil || len(legacy) != 1 || legacy[0].Level != "WARN" || legacy[0].Message != "synthetic launcher entry | pid=42" {
		t.Fatal("launcher JSON API lost level, entry or basename")
	}
	w = httptest.NewRecorder()
	app.handleLogs(w, httptest.NewRequest("GET", "/api/logs?format=text", nil))
	var snapshot map[string]string
	disk, err := os.ReadFile(launcher.path)
	if err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil ||
		snapshot["file"] != filepath.Base(launcher.path) || snapshot["text"] != string(disk) ||
		!strings.Contains(snapshot["text"], "  WARN   synthetic launcher entry | pid=42\r\n") {
		t.Fatal("launcher text API must return the file snapshot verbatim with a basename")
	}
	for i := 0; i < 3; i++ {
		session, err := logs.start("mihomo")
		if err != nil {
			t.Fatal(err)
		}
		text := fmt.Sprintf("synthetic connection %d\n", i)
		if _, err := session.current.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
		logs.stop(session)
		body := read()
		if body["text"] != text || body["file"] != filepath.Base(session.path) {
			t.Fatal("API mixed session or exposed absolute path")
		}
	}
}

func TestSessionLogConcurrentSnapshots(t *testing.T) {
	logs := newSessionLogSet(t.TempDir())
	finished := make(chan error, 1)
	go func() {
		for i := 0; i < 40; i++ {
			session, err := logs.start("mihomo")
			if err != nil {
				finished <- err
				return
			}
			_, err = session.current.Write([]byte(filepath.Base(session.path)))
			logs.stop(session)
			if err != nil {
				finished <- err
				return
			}
		}
		finished <- nil
	}()
	for {
		select {
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
			text, file, err := logs.snapshot("mihomo")
			if err != nil || text != "" && text != file {
				t.Fatalf("snapshot mixed connections: %q %q %v", text, file, err)
			}
		}
	}
}

func TestSessionLogSeparateRunsAndCoreConnections(t *testing.T) {
	sessionLogTestLocation(t)
	dir := t.TempDir()
	logs := newSessionLogSet(dir)
	stamps := []time.Time{
		time.Date(2026, 12, 3, 0, 20, 40, 123456789, time.FixedZone("test", 8*3600)),
		time.Date(2026, 12, 2, 16, 20, 41, 123456789, time.UTC),
		time.Date(2026, 12, 3, 0, 20, 42, 123456789, time.FixedZone("test", 8*3600)),
	}
	logs.now = func() time.Time { now := stamps[0]; stamps = stamps[1:]; return now }
	legacy := []byte("legacy private fixture must remain")
	legacyNames := []string{
		"launcher.log", "launcher.log.1", "mihomo.log", "mihomo.log.3", "other.log",
		"launcher-20261202T162040.123456789Z.log", "launcher-20261202T162040.123456789Z.log.1",
		"mihomo-20261202T162041.123456789Z.log", "mihomo-20261202T162041.123456789Z.log.3",
		"mihomo-2026-12-02_00-20-42.log.unmanaged", "mihomo-2026-12-02_00-20-42-001.log.1.unmanaged",
	}
	for _, name := range legacyNames {
		if err := os.WriteFile(filepath.Join(dir, name), legacy, 0600); err != nil {
			t.Fatal(err)
		}
	}
	launcher, session, err := logs.launcherWriter()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launcher.Write([]byte("first launcher session\n")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := logs.launcherWriter(); err == nil {
		t.Fatal("duplicate launcher session accepted")
	}
	firstCore, err := logs.start("mihomo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := firstCore.current.Write([]byte("first core session\n")); err != nil {
		t.Fatal(err)
	}
	_ = firstCore.current.Close()
	// A crashed/stopped core keeps its own file readable until a new connection.
	if got, err := logs.tail("mihomo"); err != nil || got != "first core session\n" {
		t.Fatalf("stopped core tail=%q %v", got, err)
	}
	logs.stop(firstCore)
	secondCore, err := logs.start("mihomo")
	if err != nil {
		t.Fatal(err)
	}
	defer logs.stop(secondCore)
	if secondCore.path == firstCore.path || filepath.Base(secondCore.path) != "mihomo-2026-12-03_00-20-42.log" {
		t.Fatalf("non-distinct or ambiguous timestamp: %q", secondCore.path)
	}
	if _, err := secondCore.current.Write([]byte("second core session\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := logs.tail("mihomo"); err != nil || got != "second core session\n" {
		t.Fatalf("current core tail=%q %v", got, err)
	}
	if got, _ := os.ReadFile(firstCore.path); string(got) != "first core session\n" {
		t.Fatalf("old core overwritten: %q", got)
	}
	logs.stop(session)
	if got, err := logs.tail("launcher"); err != nil || got != "first launcher session\n" {
		t.Fatalf("closed launcher must retain only its own session: %q %v", got, err)
	}
	for _, name := range legacyNames {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != string(legacy) {
			t.Fatalf("unmanaged log changed: %s %q %v", name, got, err)
		}
	}

	bounded := newSessionLogSet(dir)
	start := time.Date(2026, 12, 5, 1, 0, 0, 0, time.Local)
	for _, kind := range []string{"launcher", "mihomo"} {
		for i := 0; i < 7; i++ {
			stamp := start.Add(time.Duration(i) * time.Second)
			bounded.now = func() time.Time { return stamp }
			session, err := bounded.start(kind)
			if err != nil {
				t.Fatal(err)
			}
			bounded.stop(session)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, entry := range entries {
			_, fileKind, _, _, rotation, ok := sessionLogFileIdentity(entry.Name())
			if ok && fileKind == kind && rotation == 0 {
				count++
			}
		}
		if count > logRetainedSessionsPerKind {
			t.Fatalf("%s retained %d sessions, limit %d", kind, count, logRetainedSessionsPerKind)
		}
	}
	if _, err := os.Lstat(firstCore.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old recognized core session survived beyond the retention limit")
	}
	for _, name := range legacyNames {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != string(legacy) {
			t.Fatalf("retention changed unmanaged log: %s %q %v", name, got, err)
		}
	}
}

func TestSessionLogExclusiveRotationPreservesHistory(t *testing.T) {
	sessionLogTestLocation(t)
	dir := t.TempDir()
	logs := newSessionLogSet(dir)
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var sessions []*sessionLog
	for i := 0; i < 4; i++ {
		logs.now = func() time.Time { return now.Add(time.Duration(i) * time.Nanosecond) }
		session, err := logs.start("mihomo")
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, session)
		if _, err := session.current.Write([]byte(strings.Repeat("x", 12))); err != nil {
			t.Fatal(err)
		}
		logs.stop(session)
	}
	for _, session := range sessions {
		if _, err := os.Stat(session.path); err != nil {
			t.Fatalf("historical session missing: %v", err)
		}
	}
	// Exclusive creation never truncates an existing timestamp.
	if _, err := openRotatingSession(sessions[1].path, 8, 3); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing session overwritten: %v", err)
	}
	rotated, err := openRotatingSession(filepath.Join(dir, "mihomo-2026-12-03_08-00-00-009.log"), 8, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer rotated.Close()
	if _, err := rotated.Write([]byte("123456789")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(rotated.path + ".1")
	if err != nil || string(got) != "12345678" {
		t.Fatalf("session rotation lost active content: %q %v", got, err)
	}
	if err := os.WriteFile(rotated.path+".3", []byte("unrelated collision"), 0600); err != nil {
		t.Fatal(err)
	}
	other, err := openRotatingSession(filepath.Join(dir, "mihomo-2026-12-03_08-00-00-010.log"), 8, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if got, err := os.ReadFile(rotated.path + ".3"); err != nil || string(got) != "unrelated collision" {
		t.Fatalf("another session rotation touched numbered history: %q %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mihomo-not-a-session.log"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "mihomo-not-a-session.log")); err != nil || string(got) != "keep" {
		t.Fatalf("foreign log removed: %q %v", got, err)
	}
}
