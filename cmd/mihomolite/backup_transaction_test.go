package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Each case starts from the same oversized library, not from the result of
// another case. Use real local imports with only the external core stubbed.
func TestOversizedBackupDoesNotBlockLocalRecovery(t *testing.T) {
	const profileBytes = 3 << 20
	baseline := newBackupTransactionApp(t)
	baseline.profileConfigTest = func(context.Context, []byte) error { return nil }
	largeYAML := testProfileYAML + "\n#" + strings.Repeat("x", profileBytes-len(testProfileYAML)-3) + "\n"
	for i := 0; i < 22; i++ {
		if err := baseline.addLocalProfile(fmt.Sprintf("Large synthetic %02d", i), largeYAML); err != nil {
			t.Fatalf("could not add legal fixture %d: %v", i, err)
		}
	}
	store, err := baseline.loadProfileStore()
	if err != nil || len(store.Profiles) != 23 || store.ActiveID != store.Profiles[22].ID {
		t.Fatalf("invalid fixture inventory: %v", err)
	}
	adds := transactionSnapshots(t, baseline)
	if len(adds) != 1 || filepath.Base(adds[0]) != profileTransactionSlotName {
		t.Fatalf("local adds should reuse one profile journal slot, got %d", len(adds))
	}
	journal := readTransactionJournal(t, adds[0])
	if journal.State != "committed" || journal.Scoped || len(journal.Entries) != 5 {
		t.Fatal("local add did not commit a reusable journal limited to its five targets")
	}
	if _, err := os.Lstat(filepath.Join(adds[0], "backup.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("local add attempted to retain a portable snapshot")
	}
	// Delete a large, non-active profile so the total can fit again.
	deleted := store.Profiles[1].ID
	small := newOverridesBackupValidationApp(t)
	portable, err := small.exportBackup()
	if err != nil {
		t.Fatal(err)
	}
	if err := small.importBackup(portable); err != nil {
		t.Fatalf("small fixture must be importable into a normal library: %v", err)
	}
	clone := func(t *testing.T, validate bool) *Application {
		t.Helper()
		newApp := newBackupTransactionApp
		if validate {
			newApp = newOverridesBackupValidationApp
		}
		a := newApp(t)
		a.profileConfigTest = baseline.profileConfigTest
		// Copy the synthetic library, not setup journals; each operation below
		// independently proves which new recovery artifacts it retained.
		a.dataDir += "-clone"
		if err := os.CopyFS(filepath.Join(a.dataDir, "profiles"), os.DirFS(filepath.Join(baseline.dataDir, "profiles"))); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"profiles.json", "custom-rules.json", "source.yaml"} {
			raw, err := os.ReadFile(filepath.Join(baseline.dataDir, name))
			if err != nil {
				t.Fatal(err)
			}
			if err := atomicWrite(filepath.Join(a.dataDir, name), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		a.config.ConfigName = baseline.config.ConfigName
		if err := a.saveSettings(); err != nil {
			t.Fatal(err)
		}
		return a
	}
	assertFile := func(t *testing.T, path, want string) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("unexpected contents for %s (%d bytes): %v", filepath.Base(path), len(got), err)
		}
	}
	assertAbsent := func(t *testing.T, path string) {
		t.Helper()
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s should be absent: %v", filepath.Base(path), err)
		}
	}
	t.Run("portable size limit", func(t *testing.T) {
		if _, err := baseline.exportBackup(); !errors.Is(err, errBackupTooLarge) {
			t.Fatalf("portable export should still reject oversized collections: %v", err)
		}
		w := httptest.NewRecorder()
		baseline.Backup(w, httptest.NewRequest(http.MethodGet, "/api/backup", nil))
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "64 MiB") || w.Header().Get("Content-Disposition") != "" {
			t.Fatalf("oversized export should report the limit without offering a download: HTTP %d", w.Code)
		}
		if err := baseline.importBackup(make([]byte, maxBackupJSONBytes+1)); !errors.Is(err, errInvalidBackup) {
			t.Fatalf("portable import should still reject oversized input: %v", err)
		}
	})
	t.Run("delete inactive", func(t *testing.T) {
		a := clone(t, false)
		if err := a.deleteProfile(deleted); err != nil {
			t.Fatal(err)
		}
		got, err := a.loadProfileStore()
		if err != nil || len(got.Profiles) != 22 || profileIndex(got, deleted) >= 0 || got.ActiveID != store.ActiveID {
			t.Fatalf("unexpected profile list after deletion: %v", err)
		}
		assertAbsent(t, a.profileContentPath(deleted))
		dirs := transactionSnapshots(t, a)
		if len(dirs) != 1 {
			t.Fatal("expected one deletion snapshot")
		}
		assertFile(t, deleteJournalArchivePath(t, a, deleted, readTransactionJournal(t, dirs[0])), largeYAML)
		assertFile(t, filepath.Join(a.dataDir, "source.yaml"), largeYAML)
		if data, err := a.exportBackup(); err != nil || len(data) > maxBackupJSONBytes {
			t.Fatalf("deletion should make portable export possible again: %v", err)
		}
	})
	t.Run("shrink active", func(t *testing.T) {
		a := clone(t, false)
		if err := a.editActiveProfile(store.ActiveID, testProfileYAML); err != nil {
			t.Fatal(err)
		}
		got, err := a.loadProfileStore()
		if err != nil || len(got.Profiles) != 23 || got.ActiveID != store.ActiveID || got.Profiles[22].Size != int64(len(testProfileYAML)) {
			t.Fatalf("unexpected profile list after edit: %v", err)
		}
		assertFile(t, a.profileContentPath(store.ActiveID), testProfileYAML)
		assertFile(t, a.profileContentPath(store.ActiveID)+".bak", largeYAML)
		assertFile(t, filepath.Join(a.dataDir, "source.yaml"), testProfileYAML)
	})
	t.Run("restore small portable backup", func(t *testing.T) {
		a := clone(t, true)
		before := managedBackupTestHashes(t, a)
		r := httptest.NewRequest(http.MethodPost, "/api/backup", bytes.NewReader(portable))
		w := httptest.NewRecorder()
		a.Backup(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("small backup restore returned HTTP %d: %s", w.Code, w.Body.String())
		}
		got, err := a.loadProfileStore()
		if err != nil || len(got.Profiles) != 1 || got.ActiveID != store.Profiles[0].ID {
			t.Fatalf("small backup was not restored: %v", err)
		}
		assertAbsent(t, a.profileContentPath(store.ActiveID))
		assertFile(t, filepath.Join(a.dataDir, "source.yaml"), testProfileYAML)
		dirs := transactionSnapshots(t, a)
		var response struct {
			RecoverySnapshot     string `json:"recoverySnapshot"`
			LocalRecoveryJournal string `json:"localRecoveryJournal"`
		}
		if len(dirs) != 1 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.RecoverySnapshot != "" ||
			response.LocalRecoveryJournal != "data/backup-import-recovery/"+filepath.Base(dirs[0])+"/journal.json" {
			t.Fatal("restore must offer a local journal path, not an importable snapshot")
		}
		assertAbsent(t, filepath.Join(dirs[0], "backup.json"))
		journal := readTransactionJournal(t, dirs[0])
		if journal.State != "committed" || journal.Scoped {
			t.Fatal("successful restore should commit a manual transaction")
		}
		// Simulate interruption after target writes, before persisting the
		// commit marker. Start a fresh Application to run startup recovery.
		journal.State = "prepared"
		if err := writeBackupJournal(dirs[0], journal); err != nil {
			t.Fatal(err)
		}
		reopened := &Application{dataDir: a.dataDir}
		if err := reopened.recoverInterruptedBackupImports(); err != nil {
			t.Fatal(err)
		}
		if got := managedBackupTestHashes(t, reopened); !reflect.DeepEqual(got, before) || readTransactionJournal(t, dirs[0]).State != "rolled-back" {
			t.Fatal("startup recovery did not replay the journal-only transaction byte-for-byte")
		}
	})
	t.Run("roll back after a live write", func(t *testing.T) {
		a := clone(t, true)
		before := managedBackupTestHashes(t, a)
		replace := backupReplaceFile
		t.Cleanup(func() { backupReplaceFile = replace })
		calls := 0
		backupReplaceFile = func(source, target string) error {
			calls++
			if calls == 2 {
				return errors.New("synthetic mid-restore write failure")
			}
			return replace(source, target)
		}
		if err := a.importBackup(portable); !errors.Is(err, errBackupCommit) || calls != 2 {
			t.Fatalf("did not reach the injected failure after a live write: calls=%d err=%v", calls, err)
		}
		if got := managedBackupTestHashes(t, a); !reflect.DeepEqual(got, before) {
			t.Fatal("rollback did not restore all original managed files byte-for-byte")
		}
		dirs := transactionSnapshots(t, a)
		if len(dirs) != 1 || readTransactionJournal(t, dirs[0]).State != "rolled-back" || a.backupRecoveryBlocked {
			t.Fatal("rollback was not recorded as complete")
		}
		assertAbsent(t, filepath.Join(dirs[0], "backup.json"))
	})
}

func managedBackupTestHashes(t *testing.T, a *Application) map[string]string {
	t.Helper()
	paths, err := managedProfilePaths(a.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	paths = append(paths, "profiles.json", "custom-rules.json", "overrides.json", "pending-profile", "source.yaml", "@launcher.json")
	hashes := make(map[string]string, len(paths))
	for _, rel := range paths {
		data, err := os.ReadFile(backupTarget(a.dataDir, rel))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		hashes[rel] = sha256Hex(data)
	}
	return hashes
}

func newBackupTransactionApp(t *testing.T) *Application {
	t.Helper()
	dir := t.TempDir()
	logs := NewLogStore(10)
	a := &Application{baseDir: dir, dataDir: filepath.Join(dir, "data"), config: &Settings{ConfigName: "Synthetic", APISecret: "synthetic-local-key"}, logger: slog.New(logs), logStore: logs, events: NewEventHub(), proxy: &draftBrowserProxy{}}
	id := strings.Repeat("a", 64)
	now := time.Now().UTC().Format(time.RFC3339)
	if err := atomicWrite(a.profileContentPath(id), []byte(testProfileYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.saveProfileStore(profileStore{ActiveID: id, Profiles: []Profile{{ID: id, Name: "Synthetic", Source: "local", CreatedAt: now, UpdatedAt: now, Size: int64(len(testProfileYAML))}}}); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(a.customRulesPath(), []byte("[]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(a.dataDir, "source.yaml"), []byte(testProfileYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.saveSettings(); err != nil {
		t.Fatal(err)
	}
	return a
}
func transactionSnapshots(t *testing.T, a *Application) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(a.dataDir, "backup-import-recovery"))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "snapshot-") {
			found = append(found, filepath.Join(a.dataDir, "backup-import-recovery", entry.Name()))
		}
	}
	return found
}
func readTransactionJournal(t *testing.T, dir string) backupJournal {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	var journal backupJournal
	if json.Unmarshal(raw, &journal) != nil {
		t.Fatal("invalid fixture journal")
	}
	return journal
}

func TestReusableProfileJournalSlotInitializationAndRecovery(t *testing.T) {
	t.Run("empty unmarked slot is safely initialized", func(t *testing.T) {
		a := newBackupTransactionApp(t)
		root := filepath.Join(a.dataDir, "backup-import-recovery")
		slot := filepath.Join(root, profileTransactionSlotName)
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(slot, 0o700); err != nil {
			t.Fatal(err)
		}
		// Startup tolerates a crash after mkdir but before the marker write.
		if err := a.recoverInterruptedBackupImports(); err != nil {
			t.Fatal(err)
		}
		source := filepath.Join(a.dataDir, "source.yaml")
		original, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		first := []byte("first synthetic profile change")
		if err := a.commitProfileFiles([]backupFileChange{{Path: "source.yaml", Content: first}}); err != nil {
			t.Fatalf("empty interrupted slot could not be reused: %v", err)
		}
		snapshots := transactionSnapshots(t, a)
		if len(snapshots) != 1 || snapshots[0] != slot {
			t.Fatalf("profile mutation did not use the fixed slot: %v", snapshots)
		}
		marker, err := os.ReadFile(filepath.Join(slot, "profile-transaction.slot"))
		if err != nil || string(marker) != "mihomo-profile-transaction-v1\n" {
			t.Fatal("slot marker was not safely initialized")
		}
		assertJournalImage := func(want []byte) {
			t.Helper()
			got, err := os.ReadFile(filepath.Join(slot, "files", "source.yaml"))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("reused journal image changed: %q %v", got, err)
			}
		}
		journal := readTransactionJournal(t, slot)
		if journal.State != "committed" || journal.Scoped || len(journal.Entries) != 1 {
			t.Fatal("first reusable transaction did not commit with the legacy journal shape")
		}
		if _, err := os.Lstat(filepath.Join(slot, "backup.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("reusable profile journal unexpectedly retained a portable backup")
		}

		// An outstanding prepared journal blocks reuse without changing either
		// the current file or the checked image, until startup recovery runs.
		journal.State = "prepared"
		if err := writeBackupJournal(slot, journal); err != nil {
			t.Fatal(err)
		}
		if err := a.commitProfileFiles([]backupFileChange{{Path: "source.yaml", Content: []byte("must not overwrite recovery")}}); !errors.Is(err, errBackupCommit) || !a.backupRecoveryBlocked {
			t.Fatalf("prepared profile transaction was not preserved: %v", err)
		}
		assertJournalImage(original)
		if got, err := os.ReadFile(source); err != nil || !bytes.Equal(got, first) {
			t.Fatal("blocked reuse changed the live profile")
		}
		restarted := &Application{dataDir: a.dataDir}
		if err := restarted.recoverInterruptedBackupImports(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(source); err != nil || !bytes.Equal(got, original) || readTransactionJournal(t, slot).State != "rolled-back" {
			t.Fatal("startup did not finish the interrupted reusable transaction")
		}

		second := []byte("second synthetic profile change")
		if err := restarted.commitProfileFiles([]backupFileChange{{Path: "source.yaml", Content: second}}); err != nil {
			t.Fatalf("rolled-back slot could not be reused: %v", err)
		}
		if got := transactionSnapshots(t, restarted); len(got) != 1 || got[0] != slot {
			t.Fatalf("slot reuse created history instead of replacing one journal: %v", got)
		}
		assertJournalImage(original)
		journal = readTransactionJournal(t, slot)
		journal.State = "prepared"
		if err := writeBackupJournal(slot, journal); err != nil {
			t.Fatal(err)
		}
		recoveredAgain := &Application{dataDir: a.dataDir}
		if err := recoveredAgain.recoverInterruptedBackupImports(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(source); err != nil || !bytes.Equal(got, original) || readTransactionJournal(t, slot).State != "rolled-back" {
			t.Fatal("second reused journal did not recover its own original image")
		}
	})

	t.Run("unmarked slot containing unknown data is refused", func(t *testing.T) {
		a := newBackupTransactionApp(t)
		root := filepath.Join(a.dataDir, "backup-import-recovery")
		slot := filepath.Join(root, profileTransactionSlotName)
		if err := os.MkdirAll(slot, 0o700); err != nil {
			t.Fatal(err)
		}
		unknown := filepath.Join(slot, "unrecognized.bin")
		if err := os.WriteFile(unknown, []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := a.commitProfileFiles([]backupFileChange{{Path: "source.yaml", Content: []byte("must remain unchanged")}}); !errors.Is(err, errInvalidBackup) {
			t.Fatalf("unmarked nonempty slot was adopted: %v", err)
		}
		if got, err := os.ReadFile(unknown); err != nil || string(got) != "preserve" {
			t.Fatal("unknown slot data was changed")
		}
	})
}

func TestBackupFailedCommitIsDurablyRolledBack(t *testing.T) {
	a := newBackupTransactionApp(t)
	originalReplace := backupReplaceFile
	t.Cleanup(func() { backupReplaceFile = originalReplace })
	calls := 0
	backupReplaceFile = func(source, target string) error {
		calls++
		if calls == 2 {
			return errors.New("synthetic replacement failure")
		}
		return originalReplace(source, target)
	}
	source := filepath.Join(a.dataDir, "source.yaml")
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	changes := []backupFileChange{{Path: "source.yaml", Content: []byte("changed synthetic")}, {Path: "custom-rules.json", Content: []byte("[]")}}
	if err := a.commitBackupFiles(changes); err == nil {
		t.Fatal("commit unexpectedly succeeded")
	}
	got, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(original, got) {
		t.Fatal("failed commit did not restore originals")
	}
	snapshots := transactionSnapshots(t, a)
	if len(snapshots) != 1 {
		t.Fatal("missing recovery snapshot")
	}
	journal := readTransactionJournal(t, snapshots[0])
	if journal.State != "rolled-back" {
		t.Fatal("completed rollback remains pending")
	}
	userBackup, err := os.ReadFile(filepath.Join(snapshots[0], "backup.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeBackupDocument(userBackup); err != nil {
		t.Fatal("recovery snapshot is not a complete backup")
	}
	latest := []byte("new content saved after rollback")
	if err := atomicWrite(source, latest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverInterruptedBackupImports(); err != nil {
		t.Fatal(err)
	}
	got, err = os.ReadFile(source)
	if err != nil || !bytes.Equal(got, latest) {
		t.Fatal("startup replayed a completed rollback over a later save")
	}
}

func TestBackupPreparedJournalReplaysOnceAndVerifiesAllSources(t *testing.T) {
	a := newBackupTransactionApp(t)
	source := filepath.Join(a.dataDir, "source.yaml")
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.commitBackupFiles([]backupFileChange{{Path: "source.yaml", Content: []byte("synthetic committed replacement")}}); err != nil {
		t.Fatal(err)
	}
	dir := transactionSnapshots(t, a)[0]
	journal := readTransactionJournal(t, dir)
	journal.State = "prepared"
	if err := writeBackupJournal(dir, journal); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverInterruptedBackupImports(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatal("prepared journal failed to restore original")
	}
	if readTransactionJournal(t, dir).State != "rolled-back" {
		t.Fatal("recovery did not persist its completed state")
	}
	journal.State = "prepared"
	if err := writeBackupJournal(dir, journal); err != nil {
		t.Fatal(err)
	}
	if err := atomicWrite(filepath.Join(dir, "files", "source.yaml"), []byte("corrupt snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	latest := []byte("keep current on corrupt snapshot")
	if err := atomicWrite(source, latest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.recoverInterruptedBackupImports(); err == nil {
		t.Fatal("corrupt snapshot unexpectedly restored")
	}
	got, err = os.ReadFile(source)
	if err != nil || !bytes.Equal(got, latest) {
		t.Fatal("corrupt snapshot changed current content")
	}
}

func TestBackupRollbackFailureBlocksFurtherSettingsAndOperations(t *testing.T) {
	a := newBackupTransactionApp(t)
	originalReplace := backupReplaceFile
	t.Cleanup(func() { backupReplaceFile = originalReplace })
	source := filepath.Join(a.dataDir, "source.yaml")
	backupReplaceFile = func(_, target string) error {
		// Simulate the replaced source becoming unreadable while rollback attempts it.
		if target == source {
			if err := os.Remove(source); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(source, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return errors.New("synthetic unrecoverable replacement")
	}
	if err := a.commitBackupFiles([]backupFileChange{{Path: "source.yaml", Content: []byte("new synthetic")}}); err == nil {
		t.Fatal("failed commit succeeded")
	}
	if !a.backupRecoveryBlocked {
		t.Fatal("failed rollback did not block future writes")
	}
	if err := a.begin(); err == nil {
		t.Fatal("new operation allowed with pending recovery")
	}
	before, err := os.ReadFile(filepath.Join(a.baseDir, "launcher.json"))
	if err != nil {
		t.Fatal(err)
	}
	silent := true
	if _, err := a.updateRuntimeSettings(RuntimeSettingsPatch{SilentStart: &silent}); err == nil {
		t.Fatal("settings update allowed with pending recovery")
	}
	after, err := os.ReadFile(filepath.Join(a.baseDir, "launcher.json"))
	if err != nil || !bytes.Equal(before, after) || a.config.SilentStart {
		t.Fatal("blocked settings changed state")
	}
}

func TestBackupOperationBlocksRuntimeSettingsBeforeSideEffects(t *testing.T) {
	a := newBackupTransactionApp(t)
	a.operation = true
	silent := true
	if _, err := a.updateRuntimeSettings(RuntimeSettingsPatch{SilentStart: &silent}); err == nil {
		t.Fatal("settings updated during configuration operation")
	}
	if a.config.SilentStart {
		t.Fatal("blocked setting changed memory")
	}
}

func TestBackupJournalBoundsAndPathTraversalFailBeforeWrites(t *testing.T) {
	a := newBackupTransactionApp(t)
	before, err := os.ReadFile(filepath.Join(a.dataDir, "source.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	excessive := make([]backupFileChange, maxBackupJournalEntries+1)
	if err := a.commitBackupFiles(excessive); err == nil {
		t.Fatal("oversized transaction accepted")
	}
	for _, path := range []string{"../outside.yaml", "profiles/../outside.yaml", "profiles/" + strings.Repeat("a", 64) + ".yaml/extra", "C:/outside.yaml"} {
		if err := a.commitBackupFiles([]backupFileChange{{Path: path, Content: []byte("bad")}}); err == nil {
			t.Fatalf("unsafe path accepted: %s", path)
		}
	}
	after, err := os.ReadFile(filepath.Join(a.dataDir, "source.yaml"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected transaction changed current files")
	}
}
