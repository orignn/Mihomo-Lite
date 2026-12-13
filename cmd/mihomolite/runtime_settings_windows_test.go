//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"golang.org/x/sys/windows"
)

func runtimeSettingsTestApp(t *testing.T) *Application {
	t.Helper()
	dir := t.TempDir()
	return &Application{baseDir: dir, dataDir: filepath.Join(dir, "data"), config: &Settings{Listen: "127.0.0.1:17653", ConfigName: "existing-profile", APISecret: "preserve-secret"}, proxy: NewWindowsProxy()}
}

func TestRuntimeSettingsPersistAndPreserveOtherFields(t *testing.T) {
	for _, legacy := range []string{"true", "false"} {
		t.Run(legacy, func(t *testing.T) {
			a := runtimeSettingsTestApp(t)
			file := filepath.Join(a.baseDir, "launcher.json")
			original := []byte(`{"listen":"127.0.0.1:17653","configName":"existing-profile","apiSecret":"preserve-secret","silentStart":false,"closeToTray":` + legacy + `}`)
			if err := os.WriteFile(file, original, 0600); err != nil {
				t.Fatal(err)
			}
			var err error
			a.config, err = LoadSettings(file)
			if err != nil || a.config.SilentStart {
				t.Fatalf("legacy launcher settings did not load: %v", err)
			}
			if loaded, err := os.ReadFile(file); err != nil || !bytes.Equal(loaded, original) {
				t.Fatalf("legacy launcher settings changed on read: %v", err)
			}
			enabled := true
			settings, err := a.updateRuntimeSettings(RuntimeSettingsPatch{SilentStart: &enabled})
			if err != nil || !settings.SilentStart {
				t.Fatalf("silentStart did not update: %v", err)
			}
			saved, err := LoadSettings(file)
			if err != nil || !saved.SilentStart || saved.APISecret != "preserve-secret" || saved.ConfigName != "existing-profile" {
				t.Fatalf("persisted snapshot lost settings: %v", err)
			}
			data, err := os.ReadFile(file)
			if err != nil || bytes.Contains(data, []byte(`"closeToTray"`)) {
				t.Fatalf("settings save re-emitted the retired key: %v", err)
			}
			stateJSON, _ := json.Marshal(a.State())
			var body map[string]any
			if err := json.Unmarshal(stateJSON, &body); err != nil {
				t.Fatal(err)
			}
			_, retired := body["closeToTray"]
			if retired || body["autoStart"] != false || body["silentStart"] != true {
				t.Fatal("unexpected State/SSE settings snapshot")
			}
		})
	}
}

func TestConcurrentRuntimeSettingsAndProfileNames(t *testing.T) {
	a := runtimeSettingsTestApp(t)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			value := i%2 == 0
			if _, err := a.updateRuntimeSettings(RuntimeSettingsPatch{SilentStart: &value}); err != nil {
				t.Error(err)
			}
			if err := a.setConfigName("profile-" + strconv.Itoa(i)); err != nil {
				t.Error(err)
			}
			_ = a.RuntimeSettings()
		}(i)
	}
	wg.Wait()
	saved, err := LoadSettings(filepath.Join(a.baseDir, "launcher.json"))
	if err != nil {
		t.Fatal(err)
	}
	if saved.APISecret != "preserve-secret" || saved.ConfigName != a.config.ConfigName || saved.SilentStart != a.config.SilentStart {
		t.Fatal("racing save lost settings")
	}
}

func TestAtomicReplaceFailureKeepsOldFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if err := atomicWrite(path, []byte("replacement"), 0600); err == nil {
		t.Fatal("expected locked destination replacement to fail")
	}
	content, err := os.ReadFile(path)
	if err != nil || string(content) != "original" {
		t.Fatalf("failed atomic replace damaged original: %q %v", content, err)
	}
}

func TestRuntimeSettingsSilentStartFailureRollsBack(t *testing.T) {
	a := runtimeSettingsTestApp(t)
	blocked := filepath.Join(a.baseDir, "not-a-directory")
	if err := os.WriteFile(blocked, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	a.baseDir = blocked
	enabled := true
	if _, err := a.updateRuntimeSettings(RuntimeSettingsPatch{SilentStart: &enabled}); err == nil {
		t.Fatal("expected persistence failure")
	}
	if a.RuntimeSettings().SilentStart {
		t.Fatal("failed silent-start save changed in-memory state")
	}
}
