//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProfilesTransactionMoveScopeAndRecoverySafety(t *testing.T) {
	t.Run("scheduled-journal-cannot-touch-deleted-files", func(t *testing.T) {
		a, store := newProfilesTransactionFixture(t, false)
		before := profileTransactionFiles(t, a, store)
		path := "profiles/" + store.Profiles[1].ID + ".yaml"
		if err := a.commitSubscriptionFiles([]backupFileChange{{Path: path, MoveTo: path + ".deleted"}}); err == nil {
			t.Fatal("scheduled update accepted a manual archive move")
		}
		assertProfileTransactionFiles(t, before)
		raw, err := json.Marshal(backupJournal{Scoped: true, State: "prepared", Entries: []backupJournalEntry{{Path: path + ".deleted"}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = decodeManagedJournal(raw, filepath.Join(a.dataDir, "backup-import-recovery", "snapshot-subscription-"+store.Profiles[1].ID)); err == nil {
			t.Fatal("scoped recovery accepted an archive target")
		}
	})
	t.Run("both-names-missing-recover-from-checked-image", func(t *testing.T) {
		a, store := newProfilesTransactionFixture(t, false)
		before := profileTransactionFiles(t, a, store)
		id := store.Profiles[1].ID
		if err := a.deleteProfile(id); err != nil {
			t.Fatal(err)
		}
		dir, journal := profileTransactionJournal(t, a, "committed")
		archive := deleteJournalArchivePath(t, a, id, journal)
		if err := os.Remove(archive); err != nil {
			t.Fatal(err)
		}
		journal.State = "prepared"
		if err := writeBackupJournal(dir, journal); err != nil {
			t.Fatal(err)
		}
		restarted := &Application{baseDir: a.baseDir, dataDir: a.dataDir}
		if err := restarted.recoverInterruptedBackupImports(); err != nil {
			t.Fatal(err)
		}
		assertProfileTransactionFiles(t, before)
		if err := restarted.recoverInterruptedBackupImports(); err != nil {
			t.Fatal(err)
		}
		assertProfileTransactionFiles(t, before)
	})
	t.Run("reverse-move-failure-cannot-be-washed-away", func(t *testing.T) {
		a, store := newProfilesTransactionFixture(t, false)
		id := store.Profiles[1].ID
		if err := a.deleteProfile(id); err != nil {
			t.Fatal(err)
		}
		dir, journal := profileTransactionJournal(t, a, "committed")
		journal.State = "prepared"
		if err := writeBackupJournal(dir, journal); err != nil {
			t.Fatal(err)
		}
		archive := deleteJournalArchivePath(t, a, id, journal)
		before := profileTransactionFiles(t, a, store)
		before[archive] = profileTransactionRead(t, archive)
		original := backupMoveNoReplace
		t.Cleanup(func() { backupMoveNoReplace = original })
		backupMoveNoReplace = func(source, target string) error {
			if source == archive {
				return errors.New("synthetic reverse move error")
			}
			return original(source, target)
		}
		restarted := &Application{baseDir: a.baseDir, dataDir: a.dataDir}
		for i := 0; i < 2; i++ {
			if err := restarted.recoverInterruptedBackupImports(); err == nil {
				t.Fatal("failed reverse move was accepted")
			}
			assertProfileTransactionFiles(t, before)
			profileTransactionJournal(t, a, "prepared")
		}
		backupMoveNoReplace = original
		if err := restarted.recoverInterruptedBackupImports(); err != nil {
			t.Fatal(err)
		}
		profileTransactionJournal(t, a, "rolled-back")
	})
}
