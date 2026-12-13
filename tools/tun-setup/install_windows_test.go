//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
	"testing"
)

func TestTransactionRollbackOnEachMoveFailure(t *testing.T) {
	for failed := 1; failed <= len(installNames); failed++ {
		t.Run(string(rune('0'+failed)), func(t *testing.T) {
			root := t.TempDir()
			target, stage := filepath.Join(root, "target"), filepath.Join(root, "stage")
			os.Mkdir(target, 0700)
			os.Mkdir(stage, 0700)
			before, hashes := map[string]bool{}, map[string]string{}
			m := manifest{Version: "0.6.41"}
			for _, name := range installNames {
				old := []byte("old fixture " + name)
				os.WriteFile(filepath.Join(target, name), old, 0600)
				os.WriteFile(filepath.Join(stage, "old-"+name), old, 0600)
				os.WriteFile(filepath.Join(stage, name), []byte("new fixture "+name), 0600)
				sum := sha256.Sum256(old)
				before[name] = true
				hashes[name] = hex.EncodeToString(sum[:])
			}
			moves := 0
			keep, err := commitStage(target, stage, m, before, hashes, func(a, b string) error {
				moves++
				if moves == failed {
					return errors.New("synthetic move failure")
				}
				return replaceFile(a, b)
			})
			if err == nil || keep {
				t.Fatalf("expected complete rollback: retain=%t err=%v", keep, err)
			}
			if yes, _ := exists(filepath.Join(target, journalName)); yes {
				t.Fatal("journal survived a verified rollback")
			}
			for _, name := range installNames {
				sum, err := fileSHA(filepath.Join(target, name))
				if err != nil || sum != hashes[name] {
					t.Fatal("rollback changed original fixture")
				}
			}
		})
	}
}
func TestOpenFileHandlePreventsReplacement(t *testing.T) {
	root := t.TempDir()
	target, stage := filepath.Join(root, "target"), filepath.Join(root, "stage")
	os.Mkdir(target, 0700)
	os.Mkdir(stage, 0700)
	for _, name := range installNames {
		os.WriteFile(filepath.Join(target, name), []byte("old"), 0600)
		os.WriteFile(filepath.Join(stage, name), []byte("new"), 0600)
	}
	p, _ := windows.UTF16PtrFromString(filepath.Join(target, "MihomoLite.exe"))
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	keep, err := commitStage(target, stage, manifest{Version: "0.6.41"}, map[string]bool{}, map[string]string{}, replaceFile)
	if !keep || !errors.Is(err, errPending) {
		t.Fatalf("occupied file must retain transaction evidence: %t %v", keep, err)
	}
	b, _ := os.ReadFile(filepath.Join(target, "MihomoLite.exe"))
	if string(b) != "old" {
		t.Fatal("occupied fixture replaced")
	}
}

func TestPendingTransactionCannotBeOverwritten(t *testing.T) {
	root := t.TempDir()
	target, stage := filepath.Join(root, "target"), filepath.Join(root, "stage")
	os.Mkdir(target, 0700)
	os.Mkdir(stage, 0700)
	pending := filepath.Join(target, journalName)
	os.WriteFile(pending, []byte("existing fixture"), 0600)
	keep, err := commitStage(target, stage, manifest{Version: "0.6.41"}, map[string]bool{}, map[string]string{}, func(string, string) error { t.Fatal("pending journal reached mutation"); return nil })
	if !keep || !errors.Is(err, errPending) {
		t.Fatal("pending transaction not preserved")
	}
	b, _ := os.ReadFile(pending)
	if string(b) != "existing fixture" {
		t.Fatal("pending journal overwritten")
	}
}
func TestFailedRollbackRetainsEvidence(t *testing.T) {
	root := t.TempDir()
	target, stage := filepath.Join(root, "target"), filepath.Join(root, "stage")
	os.Mkdir(target, 0700)
	os.Mkdir(stage, 0700)
	before := map[string]bool{"MihomoLite.exe": true}
	keep, err := commitStage(target, stage, manifest{Version: "0.6.41"}, before, map[string]string{}, func(string, string) error { return errors.New("synthetic move") })
	if !keep || !errors.Is(err, errPending) {
		t.Fatalf("evidence lost: %t %v", keep, err)
	}
	if yes, _ := exists(filepath.Join(target, journalName)); !yes {
		t.Fatal("journal removed despite failed restore")
	}
}

func TestCommitStageRollbackSkipsUntouchedLockedFile(t *testing.T) {
	root := t.TempDir()
	target, stage := filepath.Join(root, "target"), filepath.Join(root, "stage")
	os.Mkdir(target, 0700)
	os.Mkdir(stage, 0700)
	before := map[string]bool{}
	beforeHashes := map[string]string{}
	for _, name := range installNames {
		oldContent := []byte("old-" + name)
		os.WriteFile(filepath.Join(target, name), oldContent, 0600)
		os.WriteFile(filepath.Join(stage, "old-"+name), oldContent, 0600)
		os.WriteFile(filepath.Join(stage, name), []byte("new-"+name), 0600)
		before[name] = true
		h, err := fileSHA(filepath.Join(target, name))
		if err != nil {
			t.Fatal(err)
		}
		beforeHashes[name] = h
	}
	// Hold a read-only handle without FILE_SHARE_DELETE on mihomo.exe so replacing it fails,
	// simulating a transient scanner lock during the second file move.
	p, _ := windows.UTF16PtrFromString(filepath.Join(target, "mihomo.exe"))
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)

	keep, err := commitStageWithACL(target, stage, manifest{Version: "0.6.59"}, before, beforeHashes, replaceFile, false)
	if keep || !errors.Is(err, errInstall) {
		t.Fatalf("expected clean rollback with errInstall (not errPending), got keep=%t err=%v", keep, err)
	}
	if yes, _ := exists(filepath.Join(target, journalName)); yes {
		t.Fatal("pending journal must be removed after clean rollback")
	}
	for _, name := range installNames {
		got, err := fileSHA(filepath.Join(target, name))
		if err != nil || got != beforeHashes[name] {
			t.Fatalf("target %s not restored cleanly", name)
		}
	}
}
