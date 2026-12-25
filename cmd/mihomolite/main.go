package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"encoding/json"
)

type Application struct {
	baseDir  string
	dataDir  string
	logsDir  string
	logs     *sessionLogSet
	liveLogs *coreLiveLogBuffer
	config   *Settings
	logger   *slog.Logger
	logStore *LogStore
	events   *EventHub
	proxy    systemProxy
	trayCard *trayCardSession

	mu                       sync.Mutex
	coreControl              sync.Mutex
	connectionPolicy         connectionPolicyRuntime
	connectionMode           string                      // Empty is the default system-proxy mode.
	tunStart                 tunStartFunc                // Optional isolated lifecycle test seam.
	tunRepair                func(context.Context) error // Optional isolated setup test seam.
	tunSetupRunning          bool
	tunRuleBootstrapPending  <-chan struct{} // Only owned process completion releases this gate.
	tunCleanupUnconfirmed    bool            // Remains blocked unless an eligible read-only recheck succeeds.
	tunCleanupTarget         tunSessionIdentity
	tunCleanupRechecking     bool
	tunCleanupDeferred       tunSessionIdentity
	tunCleanupDeferredClean  uint8
	tunCleanupNote           string
	tunCleanupMatch          tunAdapterMatch
	tunCleanupAttributeStop  bool
	tunCleanupProbe          func(tunSessionIdentity) tunNetworkObservation          // Optional isolated test seam.
	tunMatchProbe            func(tunSessionIdentity, bool) (tunAdapterMatch, error) // Optional isolated test seam.
	tunDNSFlush              func() error                                            // Optional isolated test seam.
	componentUpdates         *componentUpdateManager
	shuttingDown             bool
	operation                bool
	operationDone            chan struct{}
	subscriptionApplying     bool
	lifecycleContext         context.Context
	core                     *coreSession
	corePID                  int
	runtime                  RuntimeConfig
	activePorts              *PortSettings // Immutable preferences for this program lifetime.
	activeWebPort            int
	panelProxy               *panelLifecycleProxy
	proxyOn                  bool
	lastError                string
	connectionError          string
	lastMixedPort            int
	profileRevision          atomic.Uint64
	backupFiles              sync.RWMutex
	profileConfigTest        func(context.Context, []byte) error // Optional isolated validator seam for package tests.
	backupRecoveryBlocked    bool
	lastBackupSnapshot       string
	lastLocalRecoveryJournal string
	savedFileState           struct {
		profiles, rules    int
		hasConfig, pending bool
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--tun-helper" {
		os.Exit(runTunHelper(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == tunBootstrapVerb {
		os.Exit(runTunSetupBootstrap(os.Args[2:]))
	}
	detachInheritedConsole()
	exe, err := os.Executable()
	must(err)
	baseDir := filepath.Dir(exe)
	if filepath.Base(baseDir) == "mihomolite" {
		baseDir = filepath.Dir(baseDir)
	}
	silent := false
	for _, arg := range os.Args[1:] {
		if arg == "--silent" {
			silent = true
		}
	}
	if len(os.Args) > 2 && os.Args[1] == "--dir" {
		baseDir, err = filepath.Abs(os.Args[2])
		must(err)
	} else if len(os.Args) > 1 && os.Args[1] == "--dev" {
		baseDir, err = os.Getwd()
		must(err)
	}
	// Claim the instance before reading/migrating any shared configuration.
	showEvent, err := createShowEvent()
	must(err)
	defer closeShowEvent(showEvent)
	release, first, err := acquireSingleInstance()
	must(err)
	if !first {
		if !silent {
			_ = notifyExistingInstance()
		}
		return
	}
	defer release()
	// Open the timestamped launcher session before data/recovery/settings work so
	// every owned launcher run has a durable first line, including early errors.
	must(os.MkdirAll(filepath.Join(baseDir, "logs"), 0o755))
	logsDir := filepath.Join(baseDir, "logs")
	logStore := NewLogStore(200)
	appLogSet := newSessionLogSet(logsDir)
	appLog, launcherSession, logErr := appLogSet.launcherWriter()
	if logErr != nil {
		must(errors.New("无法打开启动器日志: " + logErr.Error()))
	}
	defer appLogSet.stop(launcherSession)
	must(writeLogHeader(appLog, "Launcher", time.Now()))
	logger := slog.New(multiHandler{handlers: []slog.Handler{logStore, newPrettyFileHandler(appLog, nil)}})
	startupMust := func(stage string, err error) {
		if err != nil {
			logger.Error("launcher startup initialization failed", "stage", stage, "error", err)
			must(err)
		}
	}
	startupMust("data directory", os.MkdirAll(filepath.Join(baseDir, "data"), 0o755))
	releaseRecoveryGuard, err := acquireApplicationProxyRecoveryGuard()
	startupMust("proxy recovery guard", err)
	defer releaseRecoveryGuard()
	startupProxy := newApplicationProxy()
	var recoveryErr error
	if recoverable, ok := startupProxy.(recoverableSystemProxy); ok {
		recoveryErr = recoverable.InitializeRecovery(filepath.Join(baseDir, "data"))
	}
	// Recovery precedes settings parsing, migration and listener setup.
	backupRecovery := &Application{baseDir: baseDir, dataDir: filepath.Join(baseDir, "data")}
	startupMust("backup recovery", backupRecovery.recoverInterruptedBackupImports())
	settings, err := LoadSettings(filepath.Join(baseDir, "launcher.json"))
	startupMust("settings", err)
	// The command line can force silence for one launch. Otherwise remember
	// the user's normal-start preference; autostart always passes --silent.
	silent = silent || settings.SilentStart
	settings.AutoStart, err = readAutoStartEnabled()
	startupMust("autostart preference", err)
	app := &Application{
		baseDir: baseDir,
		dataDir: filepath.Join(baseDir, "data"),
		logsDir: logsDir,
		logs:    appLogSet,
		config:  settings,
		logger:  logger, logStore: logStore, events: NewEventHub(),
		proxy: startupProxy,
	}
	if err := app.initComponentUpdates(); err != nil {
		app.connectionError = "组件更新恢复未完成，请检查组件更新记录"
		app.logger.Error("组件更新恢复未完成")
	}
	if err := app.migrateLegacySource(); err != nil {
		app.logger.Error("旧配置迁移失败", "error", err)
	}
	app.events.current = func() State { return app.State() }

	if recoveryErr != nil {
		app.connectionError = recoveryErr.Error()
		app.logger.Error("旧会话恢复未完成，请打开连接诊断", "error", recoveryErr)
	}
	if err := app.checkLegacyCore(); err != nil {
		app.connectionError = err.Error()
		app.logger.Warn("存在未核验的旧 PID 记录，请打开连接诊断")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app.lifecycleContext = ctx
	ln, err := app.listenWeb()
	startupMust("web listener", err)
	webHost := ln.Addr().String()
	url := "http://" + webHost + "/"
	session, err := newTrayCardSession(webHost)
	if err != nil {
		app.logger.Warn("未能启用托盘卡片，保留原生菜单", "error", err)
	} else {
		session.invoke = func(action string) error { return app.runTrayCardAction(action, url, stop) }
		app.trayCard = session
	}
	shutdownDone := make(chan struct{})
	server := &http.Server{Addr: webHost, Handler: app.Routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		_ = app.shutdownHTTP(server, 15*time.Second)
	}()
	trayDone := make(chan struct{})
	go func() {
		defer close(trayDone)
		runTray(ctx, app, url, stop)
	}()
	if os.Getenv("MIHOMOLITE_NO_BROWSER") != "1" {
		showDone := make(chan struct{})
		go func() {
			defer close(showDone)
			watchShowEvent(ctx, showEvent, url)
		}()
		defer func() {
			stop()
			<-showDone // No waiting on the Win32 handle once it is closed.
		}()
		if !silent {
			openURL(url)
		}
	}
	updatesDone := make(chan struct{})
	go func() {
		defer close(updatesDone)
		app.runSubscriptionUpdates(ctx)
	}()
	app.startConnectionPolicy(ctx)
	var serveErr error
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		serveErr = err
		app.logger.Error("管理服务异常退出", "error", err)
	}
	stop()
	if err := app.finishShutdown(updatesDone, shutdownDone); err != nil {
		app.logger.Error("退出清理未完成，已保留恢复记录；下次启动请打开连接诊断", "error", err)
	}
	select {
	case <-trayDone:
	case <-time.After(3 * time.Second):
		app.logger.Warn("托盘窗口清理超时")
	}
	if serveErr != nil {
		must(serveErr)
	}
}

func (a *Application) shutdownHTTP(server *http.Server, timeout time.Duration) error {
	a.mu.Lock()
	a.shuttingDown = true
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := server.Shutdown(ctx)
	if err != nil {
		_ = server.Close()
	}
	return err
}

// finishShutdown is called once, after Serve returns, to restore the proxy and stop the core.
func (a *Application) finishShutdown(updatesDone, shutdownDone <-chan struct{}) error {
	a.stopConnectionPolicy()
	<-updatesDone
	<-shutdownDone
	a.waitForOperation()
	return a.Stop()
}

func must(err error) {
	if err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, "启动失败:", err)
	if os.Getenv("MIHOMOLITE_NO_PAUSE") == "" {
		showStartupError(err)
	}
	os.Exit(1)
}

func (a *Application) State() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stateLocked()
}

func (a *Application) stateLocked() State {
	mode := a.connectionModeLocked()
	running := a.core != nil && (a.core.tun != nil || a.core.cmd != nil && a.core.cmd.Process != nil && processExists(a.corePID))
	panelReady := fileExists(filepath.Join(a.dataDir, "ui", "index.html"))
	coreReady := fileExists(filepath.Join(a.baseDir, "runtime", coreExecutable))
	profile := profileIdentity{}
	if running && a.core.ready {
		profile = a.core.profile
	}
	if a.backupFiles.TryRLock() {
		a.savedFileState.profiles = a.profileCount()
		a.savedFileState.rules = a.enabledRuleCountLocked()
		a.savedFileState.hasConfig = fileExists(filepath.Join(a.dataDir, "source.yaml"))
		a.savedFileState.pending = fileExists(a.pendingProfilePath())
		a.backupFiles.RUnlock()
	}
	proxyError := ""
	if mode == connectionModeSystem {
		proxyError = a.proxy.LastError()
	}
	trayAppearance := ""
	if a.trayCard != nil {
		trayAppearance = a.trayCard.appearance
	}
	return State{
		RuntimeSettings: a.runtimeSettingsLocked(),
		ConnectionRetry: a.connectionRetryStateLocked(),
		ConnectionMode:    mode,
		TunEnabled:        running && a.core.tun != nil && a.core.ready && !a.core.stopping,
		TunCleanupPending:  mode == connectionModeTun && a.tunCleanupUnconfirmed && a.tunCleanupDeferred.valid(),
		TunCleanupBlocked:  mode == connectionModeTun && a.tunCleanupUnconfirmed && !a.tunCleanupDeferred.valid(),
		TunInstallRequired: mode == connectionModeTun && !running && a.connectionError == errTunInstall.Error(),
		CanRepairTun:       a.canRepairTunLocked(), TunSetupRunning: a.tunSetupRunning,
		Running: running, PID: a.corePID, Busy: a.operation,
		ProxyEnabled: running && mode == connectionModeSystem && a.proxyOn, ProxyError: proxyError,
		ConfigName: a.config.ConfigName, HasConfig: a.savedFileState.hasConfig,
		RunningProfileID: profile.ID, RunningProfileName: profile.Name,
		CoreReady:  coreReady,
		PanelReady: panelReady,
		PanelURL:   a.runtime.PanelURL, HasPanelURL: running && a.core.ready && !a.core.stopping && panelReady && a.runtime.PanelURL != "",
		APIPort: a.runtime.APIPort, MixedPort: a.runtime.MixedPort,
		LastError: a.lastError, ConnectionError: a.connectionError, Version: AppVersion,
		CanImport: !running && !a.operation, CanConnect: !running && !a.operation && !a.tunRuleBootstrapCleanupPendingLocked() && !a.tunCleanupUnconfirmed && a.savedFileState.hasConfig && coreReady && (mode == connectionModeTun || panelReady),
		CanDisconnect:   !a.shuttingDown && (mode == connectionModeTun && a.operation && a.connectionPolicy.wanted || (running || a.connectionPolicy.waiting || a.connectionPolicy.attempting) && (!a.operation || a.connectionPolicy.waiting || a.connectionPolicy.attempting)),
		CustomRules:     a.savedFileState.rules,
		ProfileCount:    a.savedFileState.profiles,
		ProfilePending:  a.savedFileState.pending,
		ProfileRevision: a.profileRevision.Load(),

		TrayAppearance:          trayAppearance,
		TrayAppearanceAvailable: a.trayCard != nil,
	}
}

func (a *Application) begin() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.beginLocked()
}

// beginLocked atomically reserves an operation and its original connection intent.
func (a *Application) beginLocked() error {
	if a.shuttingDown {
		return errors.New("启动器正在退出")
	}
	if a.backupRecoveryBlocked {
		return errors.New("配置恢复事务未完成，请退出并重新启动以恢复原数据")
	}
	if a.operation {
		return errors.New("另一个操作正在进行，请稍候")
	}
	a.operation = true
	a.operationDone = make(chan struct{})
	a.connectionPolicy.operationGeneration = a.connectionPolicy.generation
	a.lastError = ""
	a.broadcastLocked()
	return nil
}

func (a *Application) finish(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.finishLocked(err)
}

func (a *Application) finishLocked(err error) {
	if err != nil {
		a.lastError = err.Error()
		a.logger.Error("操作失败", "error", err)
	}
	a.operation = false
	if a.operationDone != nil {
		close(a.operationDone)
		a.operationDone = nil
	}
	a.broadcastLocked()
}

func (a *Application) waitForOperation() {
	a.mu.Lock()
	done := a.operationDone
	a.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (a *Application) subscriptionContext(request context.Context) context.Context {
	if a.lifecycleContext != nil {
		return a.lifecycleContext
	}
	return context.WithoutCancel(request)
}

func (a *Application) broadcastLocked() { a.events.Publish(a.stateLocked()) }

func (a *Application) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.handleIndex)
	mux.HandleFunc("GET /tray", serveTrayCard)
	mux.HandleFunc("GET /tray.js", serveTrayCardScript)
	mux.HandleFunc("POST /api/tray/action", a.handleTrayCardAction)
	mux.HandleFunc("PUT /api/tray/appearance", a.handleTrayCardAppearance)
	mux.HandleFunc("GET /api/state", a.handleState)
	mux.HandleFunc("GET /api/diagnostics", a.handleDiagnostics)
	mux.HandleFunc("POST /api/tun/recheck-cleanup", a.handleTunCleanupRecheck)
	mux.HandleFunc("POST /api/tun/setup", a.handleTunSetup)
	mux.HandleFunc("POST /api/repair-proxy", a.handleRepairProxy)
	mux.HandleFunc("POST /api/restore-proxy", a.handleRestoreProxy)
	mux.HandleFunc("POST /api/recovery/keep-current-proxy", a.handleKeepCurrentProxy)
	mux.HandleFunc("POST /api/recovery/stop-leftover-core", a.handleStopLeftoverCore)
	mux.HandleFunc("POST /api/open-proxy-settings", a.handleOpenProxySettings)
	mux.HandleFunc("GET /api/logs", a.handleLogs)
	mux.HandleFunc("GET /api/events", a.handleEvents)
	mux.HandleFunc("GET /api/config", a.handleConfig)
	mux.HandleFunc("GET /api/overrides", a.Overrides)
	mux.HandleFunc("POST /api/overrides", a.Overrides)
	mux.HandleFunc("POST /api/overrides/form", a.OverrideForm)
	mux.HandleFunc("POST /api/config/preview", a.ConfigPreview)
	mux.HandleFunc("GET /api/components", a.componentsHTTP)
	mux.HandleFunc("POST /api/components", a.componentsHTTP)
	mux.HandleFunc("GET /api/profiles", a.Profiles)
	mux.HandleFunc("POST /api/profiles", a.Profiles)
	mux.HandleFunc("GET /api/backup", a.Backup)
	mux.HandleFunc("POST /api/backup", a.Backup)
	mux.HandleFunc("GET /api/profiles/{id}/update-diff", a.handleSubscriptionDiff)
	mux.HandleFunc("GET /api/rules", a.Rules)
	mux.HandleFunc("GET /api/rules/test", a.RuleTest)
	mux.HandleFunc("GET /api/core-logs", a.handleCoreLogs)
	mux.HandleFunc("PUT /api/rules", a.Rules)
	mux.HandleFunc("POST /api/import", a.handleImport)
	mux.HandleFunc("PUT /api/connection-mode", a.handleConnectionMode)
	mux.HandleFunc("POST /api/connect", a.handleConnect)
	mux.HandleFunc("POST /api/disconnect", a.handleDisconnect)
	mux.HandleFunc("POST /api/reconnect", a.handleReconnect)
	mux.HandleFunc("GET /api/panel-secret", a.handlePanelSecret)
	mux.HandleFunc("GET /api/nodes/proxies", a.handleNodesProxies)
	mux.HandleFunc("PUT /api/nodes/select", a.handleNodesSelect)
	mux.HandleFunc("POST /api/nodes/delay", a.handleNodesDelay)
	mux.HandleFunc("GET /api/nodes/connections", a.handleNodesConnections)
	mux.HandleFunc("GET /api/nodes/logs", a.handleNodesLogs)
	mux.HandleFunc("GET /api/nodes/rules", a.handleNodesRules)
	mux.HandleFunc("GET /api/settings", a.handleSettings)
	mux.HandleFunc("PUT /api/settings", a.handleSettings)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if r.Header.Get("X-Mihomo-Lite") != "1" || !sameRequestOrigin(r) {
				writeJSON(w, http.StatusForbidden, errorResponse{Error: "请求校验失败，请刷新页面后重试"})
				return
			}
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/api/profiles" || r.URL.Path == "/api/config" || r.URL.Path == "/api/rules" || strings.HasSuffix(r.URL.Path, "/update-diff")) {
			a.backupFiles.RLock()
			defer a.backupFiles.RUnlock()
		}
		mux.ServeHTTP(w, r)
	})
}

// Origin is optional for non-browser clients; a supplied value must be a single
// serialized origin matching the request scheme, host and effective port.
func sameRequestOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 {
		return false
	}
	origin, err := url.Parse(origins[0])
	if err != nil || origin.Host == "" || origin.User != nil || origin.Opaque != "" ||
		origin.Path != "" || origin.RawQuery != "" || origin.ForceQuery || strings.Contains(origins[0], "#") {
		return false
	}
	scheme, defaultPort := "http", "80"
	if r.TLS != nil {
		scheme, defaultPort = "https", "443"
	}
	if origin.Scheme != scheme {
		return false
	}
	target := &url.URL{Scheme: scheme, Host: r.Host}
	originPort, targetPort := origin.Port(), target.Port()
	if originPort == "" {
		originPort = defaultPort
	}
	if targetPort == "" {
		targetPort = defaultPort
	}
	return strings.EqualFold(origin.Hostname(), target.Hostname()) && originPort == targetPort
}

func isLoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return host == "127.0.0.1" || host == "localhost" || host == "[::1]" || host == "::1"
}

func (a *Application) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'none'; object-src 'none'; frame-ancestors 'none'")
	_, _ = w.Write([]byte(indexHTML))
}

func (a *Application) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, a.State())
}
func (a *Application) handleLogs(w http.ResponseWriter, r *http.Request) {
	// Preserve the original in-memory JSON list for existing callers. The
	// panel requests the current file tail so raw mode and copy match disk.
	if r.URL.Query().Get("format") == "text" {
		a.writeLogSnapshot(w, "launcher")
		return
	}
	if path := a.sessionLogs().path("launcher"); path != "" {
		w.Header().Set("X-Mihomo-Log-Session", filepath.Base(path))
	}
	writeJSON(w, http.StatusOK, a.logStore.Entries())
}

func (a *Application) handleEvents(w http.ResponseWriter, r *http.Request) {
	// Server.Shutdown waits for active requests; it does not cancel them. Tie
	// only the long-lived SSE handler to launcher exit, not all HTTP requests.
	var shutdown <-chan struct{}
	if a.lifecycleContext != nil {
		shutdown = a.lifecycleContext.Done()
	}
	a.events.serveHTTP(w, r, shutdown)
}

func (a *Application) handleConnect(w http.ResponseWriter, r *http.Request) {
	if err := a.requestConnect(); err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, a.State())
}

func (a *Application) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if err := a.requestDisconnect(); err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, a.State())
}

func (a *Application) handleReconnect(w http.ResponseWriter, r *http.Request) {
	if err := a.requestReconnect(); err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, a.State())
}

func (a *Application) handleConfig(w http.ResponseWriter, r *http.Request) {
	store, err := a.loadProfileStore()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: err.Error()})
		return
	}
	path := filepath.Join(a.dataDir, "source.yaml")
	if store.ActiveID != "" {
		path = a.profileContentPath(store.ActiveID)
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		content = []byte(defaultConfig)
		err = nil
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": string(content), "profileId": store.ActiveID})
}

func (a *Application) handleImport(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Content string `json:"content"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := decodeJSON(r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}
	if err := a.begin(); err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: "请先断开连接或等待当前操作完成"})
		return
	}
	name, err := a.Import(strings.NewReader(req.Content))
	a.finish(err)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": name})
}

func (a *Application) handleCoreLogs(w http.ResponseWriter, r *http.Request) {
	a.writeLogSnapshot(w, "mihomo")
}

func (a *Application) writeLogSnapshot(w http.ResponseWriter, kind string) {
	w.Header().Set("Cache-Control", "no-store")
	text, name, err := a.sessionLogs().snapshot(kind)
	if err != nil && !os.IsNotExist(err) {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "无法读取当前日志文件"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": text, "file": name})
}

func readFileTail(path string, maxBytes int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return "", err
	}
	offset := int64(0)
	if stat.Size() > maxBytes {
		offset = stat.Size() - maxBytes
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", err
	}
	content, err := io.ReadAll(io.LimitReader(file, maxBytes))
	if err != nil {
		return "", err
	}
	text := string(content)
	if offset > 0 {
		if idx := strings.IndexByte(text, '\n'); idx >= 0 {
			text = text[idx+1:]
		}
	}
	return text, nil
}

func (a *Application) handleSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if err := a.syncAutoStartFromRegistry(); err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, a.RuntimeSettings())
	case http.MethodPut:
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		req, decodeErr := decodeRuntimeSettingsPatchStrict(r)
		if err := decodeErr; err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: err.Error()})
			return
		}
		settings, err := a.updateRuntimeSettings(req)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errPortSettings) || errors.Is(err, errConnectionPolicy) {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, errorResponse{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, settings)
	default:
		w.Header().Set("Allow", "GET, PUT")
		writeJSON(w, http.StatusMethodNotAllowed, errorResponse{Error: "不支持的请求方法"})
	}
}

func (a *Application) handlePanelSecret(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.core == nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: "请先连接"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"secret": a.runtime.Secret})
}

func writeJSON(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

func decodeJSON(r *http.Request, v any) error {
	if r.Method != http.MethodGet && r.Header.Get("X-Mihomo-Lite") != "1" {
		return errors.New("请求校验失败，请刷新页面后重试")
	}
	return json.NewDecoder(r.Body).Decode(v)
}
