//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func localProfileYAMLFiles(t *testing.T, a *Application) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(a.dataDir, "profiles"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".yaml") {
			names = append(names, entry.Name())
		}
	}
	return names
}

func TestLocalProfileAddPreflightsCountAndNeverLeavesOrphans(t *testing.T) {
	a, store := newProfilesTransactionFixture(t, false)
	// Populate the count boundary without exercising add in setup.
	for i := len(store.Profiles); i < 99; i++ {
		p := Profile{ID: fmt.Sprintf("%064x", i), Name: fmt.Sprintf("Synthetic local %d", i), Source: "local", CreatedAt: store.Profiles[0].CreatedAt, UpdatedAt: store.Profiles[0].UpdatedAt, Size: int64(len(testProfileYAML))}
		profileTransactionWrite(t, a.profileContentPath(p.ID), []byte(testProfileYAML))
		store.Profiles = append(store.Profiles, p)
	}
	if err := a.saveProfileStore(store); err != nil {
		t.Fatal(err)
	}
	validate := a.profileConfigTest
	validations := 0
	a.profileConfigTest = func(ctx context.Context, rendered []byte) error {
		validations++
		return validate(ctx, rendered)
	}
	candidate := "# synthetic 100th YAML\n" + testProfileYAML
	if err := a.addLocalProfile("Synthetic 100th", candidate); err != nil {
		t.Fatalf("99→100 rejected: %v", err)
	}
	after, err := a.loadProfileStore()
	if err != nil || len(after.Profiles) != 100 || after.ActiveID == store.ActiveID || after.Profiles[99].ID != after.ActiveID {
		t.Fatalf("99→100 did not select the new entry: %v", err)
	}
	if !bytes.Equal(profileTransactionRead(t, a.profileContentPath(after.ActiveID)), []byte(candidate)) || !bytes.Equal(profileTransactionRead(t, filepath.Join(a.dataDir, "source.yaml")), []byte(candidate)) {
		t.Fatal("99→100 did not save the new live and selected YAML")
	}
	if _, err := os.Lstat(a.pendingProfilePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("idle add did not clear a stale pending marker")
	}
	files, memory, yamlNames := profileTransactionFiles(t, a, after), profileTransactionMemoryBefore(t, a), localProfileYAMLFiles(t, a)
	if len(yamlNames) != 100 || validations != 1 {
		t.Fatal("99→100 did not add exactly one validated YAML")
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := a.addLocalProfile("Synthetic over limit", testProfileYAML); err == nil || err.Error() != "最多保存 100 个配置" {
			t.Errorf("attempt %d did not report the profile limit: %v", attempt, err)
		}
		if got := localProfileYAMLFiles(t, a); !reflect.DeepEqual(yamlNames, got) {
			t.Errorf("attempt %d changed YAML inventory: got %d, want %d", attempt, len(got), len(yamlNames))
		}
		assertProfileTransactionFiles(t, files)
		assertProfileTransactionMemory(t, a, memory)
	}
	if validations != 1 {
		t.Errorf("over-limit imports ran the core validator %d times", validations-1)
	}
}

func TestLocalProfileAddIndexWriteFailureRollsBackAllTargets(t *testing.T) {
	a, store := newProfilesTransactionFixture(t, true)
	files, memory, yamlNames := profileTransactionFiles(t, a, store), profileTransactionMemoryBefore(t, a), localProfileYAMLFiles(t, a)
	wide, err := windows.UTF16PtrFromString(a.profileStorePath())
	if err != nil {
		t.Fatal(err)
	}
	// A genuine no-delete-sharing handle makes both the old and new index
	// write fail deterministically. The existing index remains readable.
	handle, err := windows.CreateFile(wide, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if handle != windows.InvalidHandle {
			_ = windows.CloseHandle(handle)
		}
	})
	const name = "Synthetic candidate"
	candidate := "# synthetic candidate\n" + testProfileYAML
	if err := a.addLocalProfile(name, candidate); err == nil {
		t.Fatal("index write unexpectedly succeeded while locked")
	}
	if got := localProfileYAMLFiles(t, a); !reflect.DeepEqual(yamlNames, got) {
		t.Errorf("failed index write left a new unindexed YAML: got %d files, want %d", len(got), len(yamlNames))
	}
	assertProfileTransactionFiles(t, files)
	assertProfileTransactionMemory(t, a, memory)
	if err := windows.CloseHandle(handle); err != nil {
		t.Fatal(err)
	}
	handle = windows.InvalidHandle
	// Simulate the next launch in the fixture only; no OS process or proxy.
	restarted := &Application{baseDir: a.baseDir, dataDir: a.dataDir}
	if err := restarted.recoverInterruptedBackupImports(); err != nil {
		t.Fatal(err)
	}
	assertProfileTransactionFiles(t, files)
	if got := localProfileYAMLFiles(t, a); !reflect.DeepEqual(yamlNames, got) {
		t.Error("startup recovery did not preserve the pre-add inventory")
	}
	if err := a.addLocalProfile(name, candidate); err != nil {
		t.Fatalf("retry after recovery failed: %v", err)
	}
	after, err := a.loadProfileStore()
	if err != nil || len(after.Profiles) != len(store.Profiles)+1 || after.ActiveID == store.ActiveID {
		t.Fatalf("retry did not persist a new active entry: %v", err)
	}
	if after.Profiles[len(store.Profiles)].ID != after.ActiveID || len(localProfileYAMLFiles(t, a)) != len(yamlNames)+1 {
		t.Error("retry left an unindexed YAML or selected the wrong ID")
	}
	for _, path := range []string{a.profileContentPath(after.ActiveID), filepath.Join(a.dataDir, "source.yaml")} {
		if !bytes.Equal(profileTransactionRead(t, path), []byte(candidate)) {
			t.Errorf("successful retry did not save candidate to %s", filepath.Base(path))
		}
	}
	if !bytes.Equal(profileTransactionRead(t, a.pendingProfilePath()), []byte(after.ActiveID)) {
		t.Error("successful running add did not mark the new selection pending")
	}
	var settings Settings
	if err := json.Unmarshal(profileTransactionRead(t, filepath.Join(a.baseDir, "launcher.json")), &settings); err != nil || settings.ConfigName != name || a.config.ConfigName != name {
		t.Errorf("successful retry did not publish the new launcher/config name: %v", err)
	}
	if a.profileRevision.Load() != memory.revision+1 || a.core != memory.core || a.corePID != memory.corePID || a.runtime != memory.runtime {
		t.Error("success did not publish exactly one revision or changed the running core")
	}
	if !bytes.Equal(profileTransactionRead(t, filepath.Join(a.dataDir, "runtime.yaml")), files[filepath.Join(a.dataDir, "runtime.yaml")]) {
		t.Error("running add changed the in-use runtime YAML")
	}
}
