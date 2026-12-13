//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"gopkg.in/yaml.v3"
)

// These tests deliberately stay serial: backupReplaceFile and backupMoveNoReplace
// are package-wide seams. Every installed hook is restored by its subtest cleanup.
// All files, including launcher.json and recovery images, belong to t.TempDir.
func newProfilesTransactionFixture(t *testing.T, running bool) (*Application, profileStore) {
	t.Helper()
	a := newBackupTransactionApp(t)
	// Production settings are normalized on load. Match that baseline so the
	// ConnectionPolicy JSON decoder does not change a zero-value test fixture.
	policy, err := normalizeConnectionPolicy(a.config.ConnectionPolicy)
	if err != nil {
		t.Fatal(err)
	}
	a.config.ConnectionPolicy = policy
	if err := a.saveSettings(); err != nil {
		t.Fatal(err)
	}
	a.profileConfigTest = func(ctx context.Context, rendered []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var config struct {
			Bind  string   `yaml:"bind-address"`
			Rules []string `yaml:"rules"`
		}
		if yaml.Unmarshal(rendered, &config) != nil || config.Bind != "127.0.0.1" || len(config.Rules) == 0 {
			return errors.New("synthetic in-memory validator rejected rendered configuration")
		}
		return nil
	}
	store, err := a.loadProfileStore()
	if err != nil {
		t.Fatal(err)
	}
	p := &store.Profiles[0]
	p.Name = "Synthetic stored profile" // Deliberately differs from the old display setting.
	p.Source, p.URL = "subscription", "https://synthetic.invalid/profile"
	p.CreatedAt, p.UpdatedAt = "2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z"
	p.Traffic = parseSubscriptionUserinfo("upload=1;download=2;total=100;expire=1900000000")
	p.TrafficScanned = true
	p.UpdatePolicy = &subscriptionUpdatePolicy{Mode: "direct", UserAgent: "synthetic-transaction/v1", Conditional: true, FailureBackoff: true}
	p.AutoUpdateHours = 24
	p.NextUpdateAt = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)
	p.DownloadCache = &subscriptionDownloadCache{URLSHA256: subscriptionResourceHash(p.URL), ResourceSHA256: subscriptionResourceHash(p.URL), UserAgentSHA256: sha256Hex([]byte(p.UpdatePolicy.UserAgent)), ContentSHA256: sha256Hex([]byte(testProfileYAML)), ETag: `"synthetic"`}
	inactive := Profile{ID: strings.Repeat("b", 64), Name: "Synthetic inactive", Source: "local", CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Size: int64(len(testProfileYAML))}
	profileTransactionWrite(t, a.profileContentPath(inactive.ID), []byte(testProfileYAML))
	store.Profiles = append(store.Profiles, inactive)
	if err := a.saveProfileStore(store); err != nil {
		t.Fatal(err)
	}
	for _, profile := range store.Profiles {
		profileTransactionWrite(t, a.profileContentPath(profile.ID)+".bak", []byte("# synthetic previous version\n"+testProfileYAML))
		profileTransactionWrite(t, a.subscriptionDiffPath(profile.ID), []byte(`{"at":"2026-01-02T00:00:00Z","before":"synthetic before","after":"synthetic after"}`))
	}
	profileTransactionWrite(t, a.pendingProfilePath(), []byte(inactive.ID+"\n"))
	profileTransactionWrite(t, filepath.Join(a.dataDir, "runtime.yaml"), []byte("# synthetic running configuration must not be replaced\n"+testProfileYAML))
	a.runtime = RuntimeConfig{MixedPort: 24681, BackendPort: 24682, APIPort: 24683, Secret: "synthetic-runtime-secret", PanelURL: "http://127.0.0.1:24683"}
	if running {
		// No exec.Cmd, OS process, proxy listener, or registry ownership is created.
		a.core = &coreSession{pid: 424242, ready: true, done: make(chan struct{})}
		a.corePID = a.core.pid
	}
	fixtureProxy := a.proxy.(*draftBrowserProxy)
	t.Cleanup(func() {
		if fixtureProxy.calls.Load() != 0 {
			t.Error("profile transaction attempted a system proxy operation")
		}
	})
	store, err = a.loadProfileStore()
	if err != nil {
		t.Fatal(err)
	}
	return a, store
}

func profileTransactionWrite(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := atomicWrite(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func profileTransactionRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func profileTransactionFiles(t *testing.T, a *Application, store profileStore) map[string][]byte {
	t.Helper()
	paths := []string{a.profileStorePath(), a.pendingProfilePath(), a.customRulesPath(), a.overridesPath(), filepath.Join(a.dataDir, "source.yaml"), filepath.Join(a.dataDir, "runtime.yaml"), filepath.Join(a.baseDir, "launcher.json")}
	for _, p := range store.Profiles {
		paths = append(paths, a.profileContentPath(p.ID), a.profileContentPath(p.ID)+".bak", a.profileContentPath(p.ID)+".deleted", a.subscriptionDiffPath(p.ID))
	}
	files := make(map[string][]byte, len(paths))
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			files[path] = nil
		} else if err != nil {
			t.Fatal(err)
		} else {
			files[path] = raw
		}
	}
	return files
}

func assertProfileTransactionFiles(t *testing.T, files map[string][]byte) {
	t.Helper()
	for path, want := range files {
		got, err := os.ReadFile(path)
		if want == nil {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("previously absent fixture file was created: %s", filepath.Base(path))
			}
		} else if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("fixture bytes not preserved: %s", filepath.Base(path))
		}
	}
}

type profileTransactionMemory struct {
	settings []byte
	config   *Settings
	core     *coreSession
	corePID  int
	runtime  RuntimeConfig
	revision uint64
}

func profileTransactionMemoryBefore(t *testing.T, a *Application) profileTransactionMemory {
	t.Helper()
	raw, err := json.Marshal(a.config)
	if err != nil {
		t.Fatal(err)
	}
	return profileTransactionMemory{settings: raw, config: a.config, core: a.core, corePID: a.corePID, runtime: a.runtime, revision: a.profileRevision.Load()}
}

func assertProfileTransactionMemory(t *testing.T, a *Application, before profileTransactionMemory) {
	t.Helper()
	after := profileTransactionMemoryBefore(t, a)
	if before.config != after.config || before.core != after.core || !reflect.DeepEqual(before, after) {
		t.Fatal("failed or no-op transaction changed settings, running identity, runtime, or profile revision")
	}
}

func assertProfileTransactionNoJournal(t *testing.T, a *Application) {
	t.Helper()
	entries, err := os.ReadDir(a.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == "backup-import-recovery" || strings.HasPrefix(entry.Name(), ".backup-import-staging-") {
			t.Fatal("rejected or no-op input created transaction artifacts")
		}
	}
}

func profileTransactionJournal(t *testing.T, a *Application, state string) (string, backupJournal) {
	t.Helper()
	snapshots := transactionSnapshots(t, a)
	var selected string
	for _, snapshot := range snapshots {
		if filepath.Base(snapshot) == profileTransactionSlotName {
			selected = snapshot
			break
		}
	}
	if selected == "" {
		if len(snapshots) != 1 {
			t.Fatalf("expected one recovery snapshot or a reusable profile slot, got %d", len(snapshots))
		}
		selected = snapshots[0]
	}
	journal := readTransactionJournal(t, selected)
	if journal.State != state {
		t.Fatalf("journal state = %s, want %s", journal.State, state)
	}
	return selected, journal
}

func assertProfileTransactionEdit(t *testing.T, a *Application, before profileStore, files map[string][]byte, memory profileTransactionMemory, content string) {
	t.Helper()
	id := before.ActiveID
	for _, path := range []string{a.profileContentPath(id), filepath.Join(a.dataDir, "source.yaml")} {
		if !bytes.Equal(profileTransactionRead(t, path), []byte(content)) {
			t.Fatalf("committed YAML missing at %s", filepath.Base(path))
		}
	}
	if !bytes.Equal(profileTransactionRead(t, a.profileContentPath(id)+".bak"), files[a.profileContentPath(id)]) {
		t.Fatal("successful edit did not retain the actual prior YAML")
	}
	after, err := a.loadProfileStore()
	if err != nil || after.ActiveID != id || len(after.Profiles) != len(before.Profiles) {
		t.Fatal("successful edit changed stable selection or profile count")
	}
	expected := before.Profiles[0]
	if after.Profiles[0].UpdatedAt == expected.UpdatedAt {
		t.Fatal("successful edit did not update metadata timestamp")
	}
	if _, err := time.Parse(time.RFC3339, after.Profiles[0].UpdatedAt); err != nil {
		t.Fatal("successful edit wrote an invalid timestamp")
	}
	expected.UpdatedAt, expected.Size, expected.DownloadCache = after.Profiles[0].UpdatedAt, int64(len(content)), nil
	if !reflect.DeepEqual(after.Profiles[0], expected) || !reflect.DeepEqual(after.Profiles[1:], before.Profiles[1:]) {
		t.Fatal("successful edit changed unrelated profile identity or subscription metadata")
	}
	var settings Settings
	if json.Unmarshal(profileTransactionRead(t, filepath.Join(a.baseDir, "launcher.json")), &settings) != nil || settings.ConfigName != expected.Name {
		t.Fatal("successful edit did not commit the stored profile name")
	}
	var wantSettings Settings
	if json.Unmarshal(memory.settings, &wantSettings) != nil {
		t.Fatal("invalid in-memory settings fixture")
	}
	wantSettings.ConfigName = expected.Name
	if a.config != memory.config || !reflect.DeepEqual(*a.config, wantSettings) || !reflect.DeepEqual(settings, wantSettings) {
		t.Fatal("successful edit changed unrelated settings or failed to publish the committed name")
	}
	if a.core != memory.core || a.corePID != memory.corePID || a.runtime != memory.runtime || a.profileRevision.Load() != memory.revision+1 {
		t.Fatal("successful edit restarted the core, changed runtime, or published the wrong revision")
	}
	if memory.core != nil {
		if string(profileTransactionRead(t, a.pendingProfilePath())) != id {
			t.Fatal("running edit did not mark the active stable ID pending")
		}
	} else if _, err := os.Stat(a.pendingProfilePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stopped edit retained a stale pending marker")
	}
	unchanged := make(map[string][]byte)
	for path, raw := range files {
		if path != a.profileStorePath() && path != a.profileContentPath(id) && path != a.profileContentPath(id)+".bak" && path != filepath.Join(a.dataDir, "source.yaml") && path != filepath.Join(a.baseDir, "launcher.json") && path != a.pendingProfilePath() {
			unchanged[path] = raw
		}
	}
	assertProfileTransactionFiles(t, unchanged)
}

func TestProfilesTransactionEditEveryTargetRollbackAndIdenticalRetry(t *testing.T) {
	for _, target := range []string{"backup", "yaml", "source", "settings", "metadata", "pending", "pending-without-prior-files"} {
		t.Run(target, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, true)
			id := store.ActiveID
			targets := map[string]string{"backup": a.profileContentPath(id) + ".bak", "yaml": a.profileContentPath(id), "source": filepath.Join(a.dataDir, "source.yaml"), "settings": filepath.Join(a.baseDir, "launcher.json"), "metadata": a.profileStorePath(), "pending": a.pendingProfilePath(), "pending-without-prior-files": a.pendingProfilePath()}
			if target == "pending-without-prior-files" {
				for _, path := range []string{a.profileContentPath(id) + ".bak", a.pendingProfilePath()} {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			}
			files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
			original, failed := backupReplaceFile, false
			t.Cleanup(func() { backupReplaceFile = original })
			backupReplaceFile = func(source, destination string) error {
				if !failed && destination == targets[target] {
					failed = true
					return errors.New("synthetic edit replacement failure")
				}
				return original(source, destination)
			}
			content := strings.ReplaceAll(testProfileYAML, "direct-test", "synthetic-edited")
			if err := a.editActiveProfile(id, content); err == nil || !failed {
				t.Fatal("targeted edit failure did not reject the transaction")
			}
			assertProfileTransactionFiles(t, files)
			assertProfileTransactionMemory(t, a, memory)
			profileTransactionJournal(t, a, "rolled-back")
			if a.backupRecoveryBlocked {
				t.Fatal("completed edit rollback blocked retry")
			}
			if err := a.editActiveProfile(id, content); err != nil {
				t.Fatal("identical input could not be retried after rollback")
			}
			assertProfileTransactionEdit(t, a, store, files, memory, content)
		})
	}
}

func TestProfilesTransactionEditNoOpPreservesCRLFAndBackup(t *testing.T) {
	for _, oldCRLF := range []bool{false, true} {
		for _, hasBackup := range []bool{false, true} {
			name := "LF-to-CRLF"
			if oldCRLF {
				name = "CRLF-to-LF"
			}
			if hasBackup {
				name += "-with-backup"
			} else {
				name += "-without-backup"
			}
			t.Run(name, func(t *testing.T) {
				a, store := newProfilesTransactionFixture(t, true)
				path := a.profileContentPath(store.ActiveID)
				old, input := testProfileYAML, strings.ReplaceAll(testProfileYAML, "\n", "\r\n")
				if oldCRLF {
					old, input = input, old
				}
				profileTransactionWrite(t, path, []byte(old))
				if !hasBackup {
					if err := os.Remove(path + ".bak"); err != nil {
						t.Fatal(err)
					}
				}
				files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
				stamp := time.Unix(1234567890, 0)
				for path, raw := range files {
					if raw != nil {
						if err := os.Chtimes(path, stamp, stamp); err != nil {
							t.Fatal(err)
						}
					}
				}
				a.profileConfigTest = func(context.Context, []byte) error { t.Fatal("no-op unexpectedly reached validator"); return nil }
				if err := a.editActiveProfile(store.ActiveID, input); err != nil {
					t.Fatal(err)
				}
				assertProfileTransactionFiles(t, files)
				assertProfileTransactionMemory(t, a, memory)
				assertProfileTransactionNoJournal(t, a)
				for path, raw := range files {
					if raw != nil {
						info, err := os.Stat(path)
						if err != nil || !info.ModTime().Equal(stamp) {
							t.Fatalf("no-op rewrote %s", filepath.Base(path))
						}
					}
				}
			})
		}
	}
}

func TestProfilesTransactionEditValidationAndStaleIDNeverWrite(t *testing.T) {
	for _, test := range []struct {
		name, content string
		stale         bool
		validations   int
	}{
		{name: "stale-id", content: "# edited\n" + testProfileYAML, stale: true},
		{name: "malformed-yaml", content: "proxies: [\n"},
		{name: "missing-proxies", content: "rules: ['MATCH,DIRECT']\n"},
		{name: "validator-rejection", content: "# edited\n" + testProfileYAML, validations: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, true)
			files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
			calls := 0
			a.profileConfigTest = func(context.Context, []byte) error { calls++; return errors.New("synthetic validation rejection") }
			id := store.ActiveID
			if test.stale {
				id = store.Profiles[1].ID
			}
			if err := a.editActiveProfile(id, test.content); err == nil {
				t.Fatal("rejected edit succeeded")
			}
			if calls != test.validations {
				t.Fatalf("validator calls = %d, want %d", calls, test.validations)
			}
			assertProfileTransactionFiles(t, files)
			assertProfileTransactionMemory(t, a, memory)
			assertProfileTransactionNoJournal(t, a)
		})
	}
}

func TestProfilesTransactionEditSuccessPreservesIdentityAndPending(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "stopped"
		if running {
			name = "running"
		}
		t.Run(name, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, running)
			files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
			content := "# synthetic manual edit\n" + testProfileYAML
			if err := a.editActiveProfile(store.ActiveID, content); err != nil {
				t.Fatal(err)
			}
			assertProfileTransactionEdit(t, a, store, files, memory, content)
			profileTransactionJournal(t, a, "committed")
		})
	}
}

func TestProfilesTransactionDeleteFailuresRollbackAndRetry(t *testing.T) {
	for _, failMove := range []bool{false, true} {
		name := "metadata-write"
		if failMove {
			name = "archive-move"
		}
		t.Run(name, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, true)
			id := store.Profiles[1].ID
			files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
			replace, move, failed, moves := backupReplaceFile, backupMoveNoReplace, false, 0
			t.Cleanup(func() { backupReplaceFile, backupMoveNoReplace = replace, move })
			backupReplaceFile = func(source, target string) error {
				if !failMove && !failed && target == a.profileStorePath() {
					failed = true
					return errors.New("synthetic metadata replacement failure")
				}
				return replace(source, target)
			}
			backupMoveNoReplace = func(source, target string) error {
				if source == a.profileContentPath(id) {
					moves++
					if failMove && !failed {
						failed = true
						return errors.New("synthetic archive move failure")
					}
				}
				return move(source, target)
			}
			if err := a.deleteProfile(id); err == nil || !failed || moves != 1 {
				t.Fatal("delete fault did not exercise the intended commit boundary")
			}
			assertProfileTransactionFiles(t, files)
			assertProfileTransactionMemory(t, a, memory)
			profileTransactionJournal(t, a, "rolled-back")
			if a.backupRecoveryBlocked {
				t.Fatal("completed delete rollback blocked retry")
			}
			if err := a.deleteProfile(id); err != nil {
				t.Fatal("same delete could not be retried after rollback")
			}
			assertProfileTransactionDeleted(t, a, store, files, memory)
		})
	}
}

func assertProfileTransactionDeleted(t *testing.T, a *Application, before profileStore, files map[string][]byte, memory profileTransactionMemory) {
	t.Helper()
	id := before.Profiles[1].ID
	path := a.profileContentPath(id)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deleted live YAML still exists")
	}
	archives, err := filepath.Glob(path + ".deleted-*")
	if err != nil || len(archives) != 1 || !bytes.Equal(profileTransactionRead(t, archives[0]), files[path]) {
		t.Fatal("archive does not contain the original YAML bytes")
	}
	after, err := a.loadProfileStore()
	if err != nil || after.ActiveID != before.ActiveID || len(after.Profiles) != 1 || !reflect.DeepEqual(after.Profiles[0], before.Profiles[0]) {
		t.Fatal("delete changed active selection or retained removed metadata")
	}
	unchanged := make(map[string][]byte)
	for file, raw := range files {
		if file != path && file != a.profileStorePath() {
			unchanged[file] = raw
		}
	}
	assertProfileTransactionFiles(t, unchanged)
	memory.revision++
	assertProfileTransactionMemory(t, a, memory)
}

func TestProfilesTransactionDeleteLockedFilesRecoverAfterUnlock(t *testing.T) {
	for _, lockMetadata := range []bool{false, true} {
		name := "yaml"
		if lockMetadata {
			name = "metadata"
		}
		t.Run(name, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, true)
			id := store.Profiles[1].ID
			files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
			path := a.profileContentPath(id)
			if lockMetadata {
				path = a.profileStorePath()
			}
			wide, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(wide, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err != nil {
				t.Fatal(err)
			}
			closed := false
			t.Cleanup(func() {
				if !closed {
					windows.CloseHandle(handle)
				}
			})
			if err := a.deleteProfile(id); err == nil {
				t.Fatal("delete succeeded despite a no-delete-sharing Windows handle")
			}
			assertProfileTransactionFiles(t, files)
			assertProfileTransactionMemory(t, a, memory)
			if err := windows.CloseHandle(handle); err != nil {
				t.Fatal(err)
			}
			closed = true
			// A locked rollback target may intentionally leave a prepared journal.
			// Startup recovery, not a real launcher restart, must finish after unlock.
			restarted := &Application{baseDir: a.baseDir, dataDir: a.dataDir}
			if err := restarted.recoverInterruptedBackupImports(); err != nil {
				t.Fatal(err)
			}
			assertProfileTransactionFiles(t, files)
			profileTransactionJournal(t, a, "rolled-back")
		})
	}
}

func TestProfilesTransactionDeleteArchiveConflictsNeverClobber(t *testing.T) {
	for _, race := range []bool{false, true} {
		name := "preexisting"
		if race {
			name = "created-after-preflight"
		}
		t.Run(name, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, true)
			id := store.Profiles[1].ID
			live := a.profileContentPath(id)
			archive := live + ".deleted" // An existing legacy archive must not block a new delete.
			foreign := []byte("# synthetic preexisting archive: do not overwrite\n")
			if !race {
				profileTransactionWrite(t, archive, foreign)
			}
			files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
			move, calls := backupMoveNoReplace, 0
			t.Cleanup(func() { backupMoveNoReplace = move })
			backupMoveNoReplace = func(source, destination string) error {
				calls++
				if race && source == live {
					archive = destination
					profileTransactionWrite(t, archive, foreign)
				}
				return move(source, destination)
			}
			err := a.deleteProfile(id)
			if calls != 1 || (err != nil) != race {
				t.Fatalf("unexpected deletion outcome for archive conflict fixture: moves=%d, err=%v", calls, err)
			}
			files[archive] = foreign
			if race {
				profileTransactionJournal(t, a, "rolled-back")
				assertProfileTransactionMemory(t, a, memory)
				assertProfileTransactionFiles(t, files)
			} else {
				profileTransactionJournal(t, a, "committed")
				assertProfileTransactionDeleted(t, a, store, files, memory)
			}
			if err := a.recoverInterruptedBackupImports(); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(profileTransactionRead(t, archive), foreign) {
				t.Fatal("preexisting archive contents changed")
			}
		})
	}
}

func TestProfilesTransactionDeleteSuccessArchivesAndJournalsMovePair(t *testing.T) {
	a, store := newProfilesTransactionFixture(t, true)
	files, memory := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a)
	id := store.Profiles[1].ID
	if err := a.deleteProfile(id); err != nil {
		t.Fatal(err)
	}
	assertProfileTransactionDeleted(t, a, store, files, memory)
	dir, journal := profileTransactionJournal(t, a, "committed")
	path := "profiles/" + id + ".yaml"
	entries := make(map[string]backupJournalEntry)
	for _, entry := range journal.Entries {
		entries[entry.Path] = entry
	}
	source := entries[path]
	destination := entries[source.MoveTo]
	if len(entries) != 3 || !source.Existed || !strings.HasPrefix(source.MoveTo, path+".deleted-") || !validBackupMove(path, source.MoveTo) || destination.Existed || destination.MoveFrom != path || source.SHA256 != sha256Hex(files[a.profileContentPath(id)]) || source.Size != int64(len(files[a.profileContentPath(id)])) || source.SHA256 != destination.SHA256 || source.Size != destination.Size {
		t.Fatal("delete journal does not contain a checked, symmetric move pair")
	}
	if _, err := os.Lstat(filepath.Join(dir, "backup.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("profile deletion unexpectedly retained a portable full-library backup")
	}
	if err := a.recoverInterruptedBackupImports(); err != nil {
		t.Fatal(err)
	}
	assertProfileTransactionDeleted(t, a, store, files, memory)
}

func TestProfilesTransactionDeletePreparedRecoveryRejectsTamperingRepeatedly(t *testing.T) {
	for _, recreatedSource := range []bool{false, true} {
		name := "archive-digest-changed"
		if recreatedSource {
			name = "source-recreated-with-different-content"
		}
		t.Run(name, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, false)
			id := store.Profiles[1].ID
			path := a.profileContentPath(id)
			if err := a.deleteProfile(id); err != nil {
				t.Fatal(err)
			}
			dir, journal := profileTransactionJournal(t, a, "committed")
			archive := deleteJournalArchivePath(t, a, id, journal)
			if recreatedSource {
				profileTransactionWrite(t, path, []byte("# synthetic independently recreated source\n"+testProfileYAML))
			} else {
				// Keep the size identical so recovery must check SHA-256, not just size.
				tampered := profileTransactionRead(t, archive)
				tampered[0] ^= 1
				profileTransactionWrite(t, archive, tampered)
			}
			journal.State = "prepared"
			if err := writeBackupJournal(dir, journal); err != nil {
				t.Fatal(err)
			}
			files := profileTransactionFiles(t, a, store)
			files[archive] = profileTransactionRead(t, archive)
			files[filepath.Join(dir, "journal.json")] = profileTransactionRead(t, filepath.Join(dir, "journal.json"))
			for attempt := 0; attempt < 2; attempt++ {
				restarted := &Application{baseDir: a.baseDir, dataDir: a.dataDir}
				if err := restarted.recoverInterruptedBackupImports(); err == nil {
					t.Fatal("conflicting prepared move was accepted by recovery")
				}
				assertProfileTransactionFiles(t, files)
				profileTransactionJournal(t, a, "prepared")
			}
		})
	}
}

func TestProfilesTransactionDeletePreparedRecoveryRestoresAndReplaysOnce(t *testing.T) {
	for _, boundary := range []string{"before-move", "after-move", "after-metadata"} {
		t.Run(boundary, func(t *testing.T) {
			a, store := newProfilesTransactionFixture(t, false)
			files := profileTransactionFiles(t, a, store)
			id := store.Profiles[1].ID
			path := a.profileContentPath(id)
			if err := a.deleteProfile(id); err != nil {
				t.Fatal(err)
			}
			dir, journal := profileTransactionJournal(t, a, "committed")
			archive := deleteJournalArchivePath(t, a, id, journal)
			files[archive] = nil
			if boundary != "after-metadata" {
				profileTransactionWrite(t, a.profileStorePath(), files[a.profileStorePath()])
			}
			if boundary == "before-move" {
				profileTransactionWrite(t, path, files[path])
				if err := os.Remove(archive); err != nil {
					t.Fatal(err)
				}
			}
			journal.State = "prepared" // Simulate interruption before the durable committed state.
			if err := writeBackupJournal(dir, journal); err != nil {
				t.Fatal(err)
			}
			restarted := &Application{baseDir: a.baseDir, dataDir: a.dataDir}
			if err := restarted.recoverInterruptedBackupImports(); err != nil {
				t.Fatal(err)
			}
			assertProfileTransactionFiles(t, files)
			profileTransactionJournal(t, a, "rolled-back")
			if _, err := a.loadProfileStore(); err != nil {
				t.Fatal("recovery left a dangling profile entry")
			}
			later := []byte("# synthetic edit after recovery\n" + testProfileYAML)
			profileTransactionWrite(t, path, later)
			files[path] = later
			if err := restarted.recoverInterruptedBackupImports(); err != nil {
				t.Fatal(err)
			}
			assertProfileTransactionFiles(t, files)
		})
	}
}
