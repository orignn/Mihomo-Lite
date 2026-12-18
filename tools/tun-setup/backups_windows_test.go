//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func backupTestRoots(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	setup, target := filepath.Join(root, "setup"), filepath.Join(root, "target")
	for _, dir := range []string{setup, target} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return setup, target
}

func backupTestWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func backupTestFixture(t *testing.T, setup string, id int, completed time.Time) string {
	t.Helper()
	stage := filepath.Join(setup, fmt.Sprintf("stage-%024x", id))
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	backupTestWrite(t, filepath.Join(stage, setupName), []byte("synthetic installer"))
	before, hashes := map[string]bool{}, map[string]string{}
	for _, name := range installNames {
		data := []byte(fmt.Sprintf("synthetic backup %d %s", id, name))
		backupTestWrite(t, filepath.Join(stage, "old-"+name), data)
		sum := sha256.Sum256(data)
		before[name], hashes[name] = true, hex.EncodeToString(sum[:])
	}
	if err := recordSuccessfulBackup(stage, "0.6.57", before, hashes, completed, false); err != nil {
		t.Fatal(err)
	}
	return stage
}

func backupTestTree(t *testing.T, root string) map[string]string {
	t.Helper()
	result := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			result[path] = "directory"
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil {
			sum := sha256.Sum256(data)
			result[path] = hex.EncodeToString(sum[:])
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestSuccessfulBackupRetention(t *testing.T) {
	for _, count := range []int{1, 3, 4, 8} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			setup, target := backupTestRoots(t)
			var stages []string
			for i := 1; i <= count; i++ {
				stages = append(stages, backupTestFixture(t, setup, i, time.Unix(int64(i), 0)))
			}
			backupTestWrite(t, filepath.Join(setup, setupName), []byte("active installer must survive"))
			if err := pruneSuccessfulBackups(setup, target, stages[count-1], false); err != nil {
				t.Fatal(err)
			}
			for i, stage := range stages {
				yes, err := exists(stage)
				if err != nil || yes != (i >= count-backupKeep) {
					t.Fatalf("stage %d: exists=%t err=%v", i, yes, err)
				}
			}
			if data, err := os.ReadFile(filepath.Join(setup, setupName)); err != nil || string(data) != "active installer must survive" {
				t.Fatal("active installer changed")
			}
		})
	}
}

func TestBackupCurrentProtectedWithClockRollbackAndTies(t *testing.T) {
	setup, target := backupTestRoots(t)
	var stages []string
	for i := 1; i <= 5; i++ {
		stages = append(stages, backupTestFixture(t, setup, i, time.Unix(100, 0)))
	}
	// The current stage is oldest by name and completion time.
	marker := filepath.Join(stages[0], backupReceiptName)
	data, _ := os.ReadFile(marker)
	var receipt backupReceipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		t.Fatal(err)
	}
	receipt.CompletedAt = time.Unix(1, 0)
	data, _ = json.Marshal(receipt)
	backupTestWrite(t, marker, data)
	if err := pruneSuccessfulBackups(setup, target, stages[0], false); err != nil {
		t.Fatal(err)
	}
	for i, stage := range stages {
		yes, _ := exists(stage)
		if yes != (i == 0 || i >= 3) {
			t.Fatalf("wrong survivor %d: %t", i, yes)
		}
	}
}

func TestBackupUnknownOrChangedStagesArePreserved(t *testing.T) {
	cases := map[string]func(*testing.T, string){
		"legacy-unmarked": func(t *testing.T, stage string) {
			if err := os.Remove(filepath.Join(stage, backupReceiptName)); err != nil {
				t.Fatal(err)
			}
		},
		"invalid-json": func(t *testing.T, stage string) {
			backupTestWrite(t, filepath.Join(stage, backupReceiptName), []byte("broken"))
		},
		"duplicate-json-field": func(t *testing.T, stage string) {
			backupTestWrite(t, filepath.Join(stage, backupReceiptName), []byte(`{"schema":1,"schema":1}`))
		},
		"oversized-marker": func(t *testing.T, stage string) {
			backupTestWrite(t, filepath.Join(stage, backupReceiptName), bytes.Repeat([]byte(" "), maxManifest+1))
		},
		"extra-file": func(t *testing.T, stage string) {
			backupTestWrite(t, filepath.Join(stage, "unknown.txt"), []byte("keep"))
		},
		"extra-directory": func(t *testing.T, stage string) {
			if err := os.Mkdir(filepath.Join(stage, "unknown"), 0700); err != nil {
				t.Fatal(err)
			}
		},
		"changed-payload": func(t *testing.T, stage string) {
			backupTestWrite(t, filepath.Join(stage, "old-mihomo.exe"), []byte("changed"))
		},
		"hard-link": func(t *testing.T, stage string) {
			if err := os.Link(filepath.Join(stage, "old-mihomo.exe"), filepath.Join(filepath.Dir(stage), "external-hardlink")); err != nil {
				t.Fatal(err)
			}
		},
		"marker-stage-mismatch": func(t *testing.T, stage string) {
			path := filepath.Join(stage, backupReceiptName)
			data, _ := os.ReadFile(path)
			backupTestWrite(t, path, bytes.Replace(data, []byte(filepath.Base(stage)), []byte("stage-ffffffffffffffffffffffff"), 1))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			setup, target := backupTestRoots(t)
			old := backupTestFixture(t, setup, 1, time.Unix(1, 0))
			mutate(t, old)
			before := backupTestTree(t, old)
			var current string
			for i := 2; i <= 6; i++ {
				current = backupTestFixture(t, setup, i, time.Unix(int64(i), 0))
			}
			if err := pruneSuccessfulBackups(setup, target, current, false); err != nil {
				t.Fatal(err)
			}
			if after := backupTestTree(t, old); !reflect.DeepEqual(before, after) {
				t.Fatal("unrecognized backup changed")
			}
		})
	}
}

func TestAnyPendingTransactionProtectsAllBackups(t *testing.T) {
	for _, body := range []string{`{"stage":"stage-000000000000000000000001"}`, "broken journal"} {
		t.Run(body, func(t *testing.T) {
			setup, target := backupTestRoots(t)
			var current string
			for i := 1; i <= 5; i++ {
				current = backupTestFixture(t, setup, i, time.Unix(int64(i), 0))
			}
			backupTestWrite(t, filepath.Join(target, journalName), []byte(body))
			before := backupTestTree(t, setup)
			if err := pruneSuccessfulBackups(setup, target, current, false); err == nil {
				t.Fatal("pending transaction ignored")
			}
			if after := backupTestTree(t, setup); !reflect.DeepEqual(before, after) {
				t.Fatal("pending transaction lost backups")
			}
		})
	}
}

func TestBackupOccupiedFileOrDirectoryRemainsWhole(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(fmt.Sprint(directory), func(t *testing.T) {
			setup, target := backupTestRoots(t)
			var current, oldest string
			for i := 1; i <= 4; i++ {
				current = backupTestFixture(t, setup, i, time.Unix(int64(i), 0))
				if i == 1 {
					oldest = current
				}
			}
			before := backupTestTree(t, oldest)
			locked := filepath.Join(oldest, "old-mihomo.exe")
			flags := uint32(0)
			if directory {
				locked, flags = oldest, windows.FILE_FLAG_BACKUP_SEMANTICS
			}
			path, _ := windows.UTF16PtrFromString(locked)
			h, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, flags, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if h != windows.InvalidHandle {
					windows.CloseHandle(h)
				}
			}()
			if err := pruneSuccessfulBackups(setup, target, current, false); err == nil {
				t.Fatal("occupied deletion must report maintenance failure")
			}
			if after := backupTestTree(t, oldest); !reflect.DeepEqual(before, after) {
				t.Fatal("occupied backup partially deleted")
			}
			windows.CloseHandle(h)
			h = windows.InvalidHandle
			if err := pruneSuccessfulBackups(setup, target, current, false); err != nil {
				t.Fatal(err)
			}
			if yes, _ := exists(oldest); yes {
				t.Fatal("unlocked backup was not retried")
			}
		})
	}
}

func TestBackupMarkerFailureDoesNotPruneOrChangeInstalledFiles(t *testing.T) {
	setup, target := backupTestRoots(t)
	var current string
	for i := 1; i <= 5; i++ {
		current = backupTestFixture(t, setup, i, time.Unix(int64(i), 0))
	}
	// An unexpected existing marker makes the stage ineligible for recording.
	before := backupTestTree(t, setup)
	backupTestWrite(t, filepath.Join(target, "MihomoLite.exe"), []byte("committed fixture"))
	var diagnostic bytes.Buffer
	maintainSuccessfulBackups(setup, target, current, "0.6.57", nil, nil, false, &diagnostic)
	if !strings.Contains(diagnostic.String(), "已保留现场") {
		t.Fatal("missing maintenance warning")
	}
	if after := backupTestTree(t, setup); !reflect.DeepEqual(before, after) {
		t.Fatal("failed marker creation pruned history")
	}
	if data, _ := os.ReadFile(filepath.Join(target, "MihomoLite.exe")); string(data) != "committed fixture" {
		t.Fatal("committed install changed")
	}
}

func TestCommittedStageBecomesSuccessfulBackup(t *testing.T) {
	setup, target := backupTestRoots(t)
	for i := 1; i <= 4; i++ {
		backupTestFixture(t, setup, i, time.Unix(int64(i), 0))
	}
	stage := backupTestFixture(t, setup, 5, time.Unix(5, 0))
	if err := os.Remove(filepath.Join(stage, backupReceiptName)); err != nil {
		t.Fatal(err)
	}
	before, hashes := map[string]bool{}, map[string]string{}
	m := manifest{Version: "0.6.57"}
	for _, name := range installNames {
		old, err := os.ReadFile(filepath.Join(stage, "old-"+name))
		if err != nil {
			t.Fatal(err)
		}
		backupTestWrite(t, filepath.Join(target, name), old)
		sum := sha256.Sum256(old)
		before[name], hashes[name] = true, hex.EncodeToString(sum[:])
		data := []byte("new committed " + name)
		backupTestWrite(t, filepath.Join(stage, name), data)
		if name == "MihomoLite.exe" || name == "mihomo.exe" {
			sum = sha256.Sum256(data)
			m.Files = append(m.Files, releaseFile{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		}
	}
	keep, err := commitStageWithACL(target, stage, m, before, hashes, replaceFile, false)
	if err != nil || !keep {
		t.Fatalf("commit: %t %v", keep, err)
	}
	if pending, _ := exists(filepath.Join(target, journalName)); pending {
		t.Fatal("successful commit retained pending")
	}
	var diagnostic bytes.Buffer
	maintainSuccessfulBackups(setup, target, stage, m.Version, before, hashes, false, &diagnostic)
	if diagnostic.Len() != 0 {
		t.Fatal(diagnostic.String())
	}
	if b, err := openSuccessfulBackup(stage, false, false); err != nil {
		t.Fatal(err)
	} else {
		b.close()
	}
	entries, err := os.ReadDir(setup)
	if err != nil || len(entries) != backupKeep {
		t.Fatalf("got %d backups: %v", len(entries), err)
	}
}

func TestFirstInstallBackupAndReceiptWriteFailure(t *testing.T) {
	setup, target := backupTestRoots(t)
	stage := filepath.Join(setup, "stage-000000000000000000000001")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	backupTestWrite(t, filepath.Join(stage, setupName), []byte("synthetic installer"))
	called := false
	err := recordBackupReceipt(stage, "0.6.57", nil, nil, time.Unix(1, 0), false, func(string, []byte) error {
		called = true
		return windows.ERROR_DISK_FULL
	})
	if !called || err == nil {
		t.Fatal("receipt write failure not exercised")
	}
	if yes, _ := exists(filepath.Join(stage, backupReceiptName)); yes {
		t.Fatal("failed write authenticated backup")
	}
	var diagnostic bytes.Buffer
	maintainSuccessfulBackups(setup, target, stage, "0.6.57", nil, nil, false, &diagnostic)
	if diagnostic.Len() != 0 {
		t.Fatal(diagnostic.String())
	}
	b, err := openSuccessfulBackup(stage, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	if len(b.receipt.Files) != 1 || b.receipt.Files[0].Name != setupName {
		t.Fatal("incorrect first-install snapshot")
	}
}

func TestPartialBackupDeletionPreservesUnrecognizedRemainder(t *testing.T) {
	for _, failAt := range []int{2, 7} {
		t.Run(fmt.Sprint(failAt), func(t *testing.T) {
			setup, target := backupTestRoots(t)
			oldest := backupTestFixture(t, setup, 1, time.Unix(1, 0))
			backupTestWrite(t, filepath.Join(target, "MihomoLite.exe"), []byte("committed fixture"))
			installed := backupTestTree(t, target)
			calls := 0
			err := removeSuccessfulBackupWith(oldest, false, func(h windows.Handle) error {
				calls++
				if calls == failAt {
					return windows.ERROR_ACCESS_DENIED
				}
				return markBackupDeleted(h)
			})
			if err == nil || calls != failAt {
				t.Fatalf("delete failure not injected: %v %d", err, calls)
			}
			if b, err := openSuccessfulBackup(oldest, false, false); err == nil {
				b.close()
				t.Fatal("partial backup still authenticated")
			}
			remaining := backupTestTree(t, oldest)
			var current string
			for i := 2; i <= 6; i++ {
				current = backupTestFixture(t, setup, i, time.Unix(int64(i), 0))
			}
			if err := pruneSuccessfulBackups(setup, target, current, false); err != nil {
				t.Fatal(err)
			}
			if after := backupTestTree(t, oldest); !reflect.DeepEqual(remaining, after) {
				t.Fatal("unknown remainder changed")
			}
			if after := backupTestTree(t, target); !reflect.DeepEqual(installed, after) {
				t.Fatal("maintenance touched committed target or pending")
			}
		})
	}
}

func TestUntrustedBackupACLRejected(t *testing.T) {
	setup, _ := backupTestRoots(t)
	stage := backupTestFixture(t, setup, 1, time.Unix(1, 0))
	before := backupTestTree(t, stage)
	if b, err := openSuccessfulBackup(stage, true, true); err == nil {
		b.close()
		t.Fatal("user-writable fixture accepted as protected backup")
	}
	if after := backupTestTree(t, stage); !reflect.DeepEqual(before, after) {
		t.Fatal("untrusted backup changed")
	}
	// Even if an extra admin SID were passed, a user-owned directory must still
	// be rejected because Owner is not a trusted system/admin SID.
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil {
		t.Fatalf("read token user: %v", err)
	}
	path, _ := windows.UTF16PtrFromString(stage)
	h, err := windows.CreateFile(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if trustedACLWithExtra(h, false, user.User.Sid) {
		t.Fatal("user-owned directory must never pass trustedBackupACL even with extraAdmin")
	}
}

func TestBackupReparsePointsAreNeverFollowed(t *testing.T) {
	for _, directory := range []bool{false, true} {
		t.Run(fmt.Sprint(directory), func(t *testing.T) {
			setup, target := backupTestRoots(t)
			old := backupTestFixture(t, setup, 1, time.Unix(1, 0))
			external := backupTestFixture(t, setup, 10, time.Unix(1, 0))
			link, destination := filepath.Join(old, "old-mihomo.exe"), filepath.Join(external, "old-mihomo.exe")
			if directory {
				link, destination = filepath.Join(setup, "stage-000000000000000000000000"), external
			} else if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(destination, link); err != nil {
				t.Skipf("symbolic link creation unavailable in this isolated token: %v", err)
			}
			externalBefore := backupTestTree(t, external)
			if b, err := openSuccessfulBackup(link, false, true); directory && err == nil {
				b.close()
				t.Fatal("directory reparse accepted")
			}
			if !directory {
				if b, err := openSuccessfulBackup(old, false, true); err == nil {
					b.close()
					t.Fatal("file reparse accepted")
				}
			}
			var current string
			for i := 2; i <= 5; i++ {
				current = backupTestFixture(t, setup, i, time.Unix(int64(i+10), 0))
			}
			// External data is deliberately unmarked so it cannot be a cleanup candidate.
			if err := os.Remove(filepath.Join(external, backupReceiptName)); err != nil {
				t.Fatal(err)
			}
			delete(externalBefore, filepath.Join(external, backupReceiptName))
			if err := pruneSuccessfulBackups(setup, target, current, false); err != nil {
				t.Fatal(err)
			}
			if after := backupTestTree(t, external); !reflect.DeepEqual(externalBefore, after) {
				t.Fatal("reparse target changed")
			}
		})
	}
}
