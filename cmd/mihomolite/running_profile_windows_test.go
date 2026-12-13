//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The process handle is read only and used solely by State/processExists.
// These tests never call Stop with this handle, start an executable or use the
// Windows proxy backend. Every saved file belongs to t.TempDir.
func runningProfileSnapshotFixture(t *testing.T) (*Application, profileStore, *coreSession) {
	t.Helper()
	a, store := newProfilesTransactionFixture(t, false)
	profile, _, err := a.readSelectedProfileSource()
	if err != nil {
		t.Fatal(err)
	}
	process, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Release() })
	session := &coreSession{profile: profile, cmd: &exec.Cmd{Process: process}, pid: os.Getpid(), ready: true, done: make(chan struct{})}
	a.core, a.corePID = session, session.pid
	return a, store, session
}

func assertRunningProfile(t *testing.T, a *Application, want profileIdentity) {
	t.Helper()
	state := a.State()
	if !state.Running || state.RunningProfileID != want.ID || state.RunningProfileName != want.Name {
		t.Fatalf("running profile mismatch: running=%v ID=%q name=%q", state.Running, state.RunningProfileID, state.RunningProfileName)
	}
}

func TestRunningProfileSnapshotSurvivesSelectionRenameAndDelete(t *testing.T) {
	a, store, session := runningProfileSnapshotFixture(t)
	original := session.profile
	selected := store.Profiles[1]
	if err := a.switchProfile(selected.ID); err != nil {
		t.Fatal(err)
	}
	assertRunningProfile(t, a, original)
	if state := a.State(); state.ConfigName != selected.Name || !state.ProfilePending {
		t.Fatal("selected profile was not kept separate from running profile")
	}
	if err := a.renameProfile(original.ID, "Renamed saved profile"); err != nil {
		t.Fatal(err)
	}
	assertRunningProfile(t, a, original)
	if err := a.deleteProfile(original.ID); err != nil {
		t.Fatal(err)
	}
	assertRunningProfile(t, a, original)
	if selectedSource, content, err := a.readSelectedProfileSource(); err != nil || selectedSource.ID != selected.ID || selectedSource.Name != selected.Name || !bytes.Equal(content, []byte(testProfileYAML)) {
		t.Fatalf("selected source identity and bytes drifted: identity=%+v err=%v", selectedSource, err)
	}
}

func TestRunningProfileSameIDEditKeepsPendingAndCapturedName(t *testing.T) {
	a, _, session := runningProfileSnapshotFixture(t)
	original := session.profile
	if err := a.renameProfile(original.ID, "New selected name"); err != nil {
		t.Fatal(err)
	}
	if err := a.editActiveProfile(original.ID, testProfileYAML+"\n# synthetic same-ID edit\n"); err != nil {
		t.Fatal(err)
	}
	assertRunningProfile(t, a, original)
	state := a.State()
	if state.ConfigName != "New selected name" || !state.ProfilePending {
		t.Fatal("same-ID saved edits must remain pending")
	}
	response := httptest.NewRecorder()
	a.Backup(response, httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader("{}")))
	if response.Code != http.StatusConflict {
		t.Fatal("backup restore should require the running session to stop")
	}
	assertRunningProfile(t, a, original)
}

func TestRunningProfileReadyAndExitBoundaries(t *testing.T) {
	for _, matching := range []bool{false, true} {
		t.Run(strconv.FormatBool(matching), func(t *testing.T) {
			a, store, session := runningProfileSnapshotFixture(t)
			original := session.profile
			session.ready = false
			assertRunningProfile(t, a, profileIdentity{})
			pendingID := store.Profiles[1].ID
			if matching {
				pendingID = original.ID
			}
			profileTransactionWrite(t, a.pendingProfilePath(), []byte(pendingID))
			a.proxy = &lifecycleProxy{}
			active, err := a.enableCoreProxy(session, 24681)
			if !active || err != nil {
				t.Fatalf("fake ready failed: %v %v", active, err)
			}
			assertRunningProfile(t, a, original)
			if fileExists(a.pendingProfilePath()) == matching {
				t.Fatal("ready cleared a different selection or failed to clear its applied marker")
			}
			a.handleCoreExit(session.pid, nil) // Cleanup path only; never stops the process.
			state := a.State()
			if state.Running || state.RunningProfileID != "" || state.RunningProfileName != "" {
				t.Fatal("exit exposed stale running identity")
			}
		})
	}
}

func TestRunningProfileFailedStartAndConfirmedStopAreEmpty(t *testing.T) {
	a, store := newProfilesTransactionFixture(t, false)
	a.proxy = &lifecycleProxy{}
	// Reach rendering after the pending marker used to be prematurely removed.
	// Invalid YAML guarantees this placeholder can never be executed.
	profileTransactionWrite(t, filepath.Join(a.baseDir, "runtime", coreExecutable), []byte("synthetic never-executed placeholder"))
	profileTransactionWrite(t, filepath.Join(a.dataDir, "ui", "index.html"), []byte("synthetic UI"))
	profileTransactionWrite(t, a.profileContentPath(store.ActiveID), []byte("synthetic: ["))
	if err := a.startCore(); err == nil || !strings.Contains(err.Error(), "准备运行配置失败") {
		t.Fatalf("invalid synthetic YAML must reject start before execution: %v", err)
	}
	if !fileExists(a.pendingProfilePath()) {
		t.Fatal("failed start discarded the pending marker")
	}
	state := a.State()
	if state.Running || state.RunningProfileName != "" || state.RunningProfileID != "" {
		t.Fatal("failed start exposed an identity")
	}
	done := make(chan struct{})
	close(done)
	a.core = &coreSession{cmd: &exec.Cmd{}, done: done, profile: profileIdentity{ID: strings.Repeat("a", 64), Name: "stopped snapshot"}}
	a.corePID = 0 // No OS process can be stopped by this fixture.
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	state = a.State()
	if state.Running || state.RunningProfileName != "" || state.RunningProfileID != "" {
		t.Fatal("confirmed stop exposed an identity")
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["runningProfileId"] != "" || fields["runningProfileName"] != "" {
		t.Fatal("empty running fields must always be serialized as strings")
	}
}

func runningProfilePanelFixture(t *testing.T, a *Application, status int) *panelLifecycleProxy {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/configs" {
			t.Error("unexpected synthetic backend path")
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(backend.Close)
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	panel := &panelLifecycleProxy{app: a, target: target, proxy: httputil.NewSingleHostReverseProxy(target)}
	panel.proxy.Transport = &http.Transport{Proxy: nil}
	panel.proxy.ModifyResponse = panel.observeConfigResponse
	server := httptest.NewServer(panel)
	panel.server = server.Config
	t.Cleanup(server.Close)
	portOf := func(rawURL string) int {
		parsed, err := url.Parse(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		_, port, err := net.SplitHostPort(parsed.Host)
		if err != nil {
			t.Fatal(err)
		}
		value, err := strconv.Atoi(port)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	a.panelProxy = panel
	a.runtime.BackendPort, a.runtime.APIPort = portOf(backend.URL), portOf(server.URL)
	return panel
}

func TestRunningProfileRulesReloadCommitsOnlySuccessfulApply(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			a, store, session := runningProfileSnapshotFixture(t)
			original := session.profile
			selected := store.Profiles[1]
			if err := a.switchProfile(selected.ID); err != nil {
				t.Fatal(err)
			}
			runningProfilePanelFixture(t, a, status)
			err := a.applyRules(context.Background(), a.runtime, []CustomRule{})
			if status == http.StatusNoContent {
				if err != nil {
					t.Fatal(err)
				}
				assertRunningProfile(t, a, profileIdentity{ID: selected.ID, Name: selected.Name})
				if fileExists(a.pendingProfilePath()) {
					t.Fatal("successful apply left its matching pending marker")
				}
				if session.configGeneration != 1 {
					t.Fatal("successful panel write was not observed")
				}
			} else {
				if err == nil {
					t.Fatal("failed backend reload reported success")
				}
				assertRunningProfile(t, a, original)
				if !fileExists(a.pendingProfilePath()) {
					t.Fatal("failed reload cleared pending")
				}
			}
		})
	}
}

func TestRunningProfileSameIDRulesReloadClearsPending(t *testing.T) {
	a, _, session := runningProfileSnapshotFixture(t)
	original := session.profile
	if err := a.renameProfile(original.ID, "Renamed same-ID profile"); err != nil {
		t.Fatal(err)
	}
	if err := a.editActiveProfile(original.ID, testProfileYAML+"\n# synthetic same-ID applied edit\n"); err != nil {
		t.Fatal(err)
	}
	assertRunningProfile(t, a, original)
	runningProfilePanelFixture(t, a, http.StatusNoContent)
	if err := a.applyRules(context.Background(), a.runtime, []CustomRule{}); err != nil {
		t.Fatal(err)
	}
	assertRunningProfile(t, a, profileIdentity{ID: original.ID, Name: "Renamed same-ID profile"})
	if fileExists(a.pendingProfilePath()) {
		t.Fatal("same-ID successful apply must clear pending")
	}
}

func TestRunningProfileRulesValidationFailurePreservesSnapshot(t *testing.T) {
	a, store, session := runningProfileSnapshotFixture(t)
	original := session.profile
	if err := a.switchProfile(store.Profiles[1].ID); err != nil {
		t.Fatal(err)
	}
	a.profileConfigTest = func(context.Context, []byte) error { return errors.New("synthetic rejection") }
	if err := a.applyRules(context.Background(), a.runtime, []CustomRule{}); err == nil {
		t.Fatal("rejected YAML unexpectedly applied")
	}
	assertRunningProfile(t, a, original)
	if !fileExists(a.pendingProfilePath()) {
		t.Fatal("validation failure cleared pending")
	}
}

func TestRunningProfileUnknownPanelLoadAndStaleResponses(t *testing.T) {
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			a, _, session := runningProfileSnapshotFixture(t)
			original := session.profile
			panel := runningProfilePanelFixture(t, a, http.StatusNoContent)
			if err := a.localAPI(context.Background(), a.runtime, method, "/configs", map[string]string{}, nil); err != nil {
				t.Fatal(err)
			}
			want, generation := original, uint64(0)
			if method == http.MethodPut {
				want, generation = profileIdentity{}, 1
			}
			assertRunningProfile(t, a, want)
			if !fileExists(a.pendingProfilePath()) || session.configGeneration != generation {
				t.Fatal("full PUT must invalidate source identity; live PATCH must preserve it; both keep pending")
			}
			newIdentity := profileIdentity{ID: strings.Repeat("c", 64), Name: "New session"}
			session.profile = newIdentity
			a.panelProxy = &panelLifecycleProxy{app: a} // An old response must not alter a replacement panel/session.
			request := httptest.NewRequest(http.MethodPut, "/configs", nil)
			if err := panel.observeConfigResponse(&http.Response{StatusCode: http.StatusNoContent, Request: request}); err != nil {
				t.Fatal(err)
			}
			assertRunningProfile(t, a, newIdentity)
		})
	}
}

func TestRunningProfileConcurrentUnknownLoadKeepsRulesResultUnknown(t *testing.T) {
	a, store, _ := runningProfileSnapshotFixture(t)
	if err := a.switchProfile(store.Profiles[1].ID); err != nil {
		t.Fatal(err)
	}
	runningProfilePanelFixture(t, a, http.StatusNoContent)
	validate := a.profileConfigTest
	entered, release := make(chan struct{}), make(chan struct{})
	a.profileConfigTest = func(ctx context.Context, rendered []byte) error {
		close(entered)
		<-release
		return validate(ctx, rendered)
	}
	done := make(chan error, 1)
	go func() { done <- a.applyRules(context.Background(), a.runtime, []CustomRule{}) }()
	lifecycleWait(t, entered, "rules validation entered")
	err := a.localAPI(context.Background(), a.runtime, http.MethodPut, "/configs", map[string]string{}, nil)
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertRunningProfile(t, a, profileIdentity{})
	if !fileExists(a.pendingProfilePath()) {
		t.Fatal("ambiguous overlapping apply discarded pending")
	}
	if !fileExists(filepath.Join(a.dataDir, "runtime.yaml")) {
		t.Fatal("synthetic runtime path missing")
	}
}
