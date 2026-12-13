//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProfileDeleteAfterRestoreUsesUniqueArchive(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		name := "second-delete-committed"
		if interrupted {
			name = "second-delete-startup-recovery"
		}
		t.Run(name, func(t *testing.T) {
			a := newOverridesBackupValidationApp(t)
			store, err := a.loadProfileStore()
			if err != nil {
				t.Fatal(err)
			}
			id := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			live := a.profileContentPath(id)
			original := []byte(testProfileYAML)
			firstDeletion := []byte("# distinct first deletion bytes\n" + testProfileYAML)
			profileTransactionWrite(t, live, original)
			store.Profiles = append(store.Profiles, Profile{ID: id, Name: "Recovered synthetic", Source: "local", CreatedAt: store.Profiles[0].CreatedAt, UpdatedAt: store.Profiles[0].UpdatedAt, Size: int64(len(original))})
			if err := a.saveProfileStore(store); err != nil {
				t.Fatal(err)
			}
			portable, err := a.exportBackup()
			if err != nil {
				t.Fatal(err)
			}
			profileTransactionWrite(t, live, firstDeletion)
			if err := a.deleteProfile(id); err != nil {
				t.Fatalf("first deletion failed: %v", err)
			}
			firstDir, firstJournal := profileTransactionJournal(t, a, "committed")
			firstArchive := deleteJournalArchivePath(t, a, id, firstJournal)
			if err := a.importBackup(portable); err != nil {
				t.Fatalf("backup did not restore the same stable ID: %v", err)
			}
			if !bytes.Equal(profileTransactionRead(t, live), original) || !bytes.Equal(profileTransactionRead(t, firstArchive), firstDeletion) {
				t.Fatal("restoring a backup modified the first archive or did not restore the second input")
			}
			before := profileTransactionFiles(t, a, store)
			before[firstArchive] = firstDeletion
			if err := a.deleteProfile(id); err != nil {
				t.Fatalf("second deletion after restoring the same ID failed: %v", err)
			}
			secondDir, secondJournal := profileTransactionJournal(t, a, "committed")
			if secondDir != firstDir {
				t.Fatal("second deletion did not reuse the profile transaction slot")
			}
			secondArchive := deleteJournalArchivePath(t, a, id, secondJournal)
			if firstArchive == secondArchive || !bytes.Equal(profileTransactionRead(t, firstArchive), firstDeletion) || !bytes.Equal(profileTransactionRead(t, secondArchive), original) {
				t.Fatal("deletions did not retain distinct archive names and contents")
			}
			after, err := a.loadProfileStore()
			if err != nil || profileIndex(after, id) >= 0 || after.ActiveID != store.ActiveID {
				t.Fatalf("second deletion left inconsistent selection: %v", err)
			}
			if !interrupted {
				return
			}
			// The live targets are those after the second deletion; simulate an
			// interruption immediately before its durable committed marker.
			secondJournal.State = "prepared"
			if err := writeBackupJournal(secondDir, secondJournal); err != nil {
				t.Fatal(err)
			}
			restarted := &Application{baseDir: a.baseDir, dataDir: a.dataDir}
			for i := 0; i < 2; i++ {
				if err := restarted.recoverInterruptedBackupImports(); err != nil {
					t.Fatalf("second deletion did not replay cleanly on startup: %v", err)
				}
				assertProfileTransactionFiles(t, before)
				if _, err := os.Lstat(secondArchive); !errors.Is(err, os.ErrNotExist) || readTransactionJournal(t, secondDir).State != "rolled-back" {
					t.Fatal("second archive was not rolled back exactly once")
				}
			}
		})
	}
}

func deleteJournalArchivePath(t *testing.T, a *Application, id string, journal backupJournal) string {
	t.Helper()
	path := "profiles/" + id + ".yaml"
	for _, entry := range journal.Entries {
		if entry.Path == path && entry.MoveTo != "" {
			return backupTarget(a.dataDir, entry.MoveTo)
		}
	}
	t.Fatal("missing archive path in deletion journal")
	return ""
}

func TestProfileDeleteLegacyArchiveJournalStillReplays(t *testing.T) {
	a, store := newProfilesTransactionFixture(t, false)
	id := store.Profiles[1].ID
	before := profileTransactionFiles(t, a, store)
	path := "profiles/" + id + ".yaml"
	legacyPath := path + ".deleted"
	encoded, err := encodeProfileStore(profileStore{ActiveID: store.ActiveID, Profiles: store.Profiles[:1]})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.commitBackupFiles([]backupFileChange{{Path: path, MoveTo: legacyPath}, {Path: "profiles.json", Content: encoded}}); err != nil {
		t.Fatal(err)
	}
	dir, journal := profileTransactionJournal(t, a, "committed")
	if archive := deleteJournalArchivePath(t, a, id, journal); archive != filepath.Join(a.profileDir(), id+".yaml.deleted") {
		t.Fatal("fixture did not write the legacy archive")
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
	profileTransactionJournal(t, a, "rolled-back")
}
