package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"time"
)

const (
	connectionModeSystem = "system"
	connectionModeTun    = "tun"
	tunAdapterPrefix     = "MihomoLite-"
	tunMaxConfig         = 180 << 20
)

// The native helper owns the core. Closing the control pipe requests graceful
// shutdown; losing the launcher does the same without any PID-file recovery.
type tunProcess struct {
	pid         int
	panelPort   int
	panelSecret string
	selections  *tunSelectionState
	identity    tunSessionIdentity
	stop        func()
	done        <-chan struct{}
	result      func() error // Valid after done closes.
}

type tunStartFunc func(context.Context, string, string, []byte) (*tunProcess, error)

func (a *Application) connectionModeLocked() string {
	if a.connectionMode == connectionModeTun {
		return connectionModeTun
	}
	return connectionModeSystem
}

func (a *Application) handleConnectionMode(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256)
	content, err := io.ReadAll(r.Body)
	var mode string
	if err == nil {
		var fields map[string]json.RawMessage
		fields, err = decodeStrictObject(content, map[string]bool{"mode": true})
		if err == nil {
			err = json.Unmarshal(fields["mode"], &mode)
		}
	}
	if err != nil || mode != connectionModeSystem && mode != connectionModeTun {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "连接模式必须是 system 或 tun"})
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.core != nil || a.operation || a.shuttingDown || a.connectionPolicy.waiting || a.connectionPolicy.attempting {
		writeJSON(w, http.StatusConflict, errorResponse{Error: "请先断开连接并等待当前操作结束"})
		return
	}
	if a.tunRuleBootstrapCleanupPendingLocked() {
		writeJSON(w, http.StatusConflict, errorResponse{Error: errTunRuleBootstrapPending.Error()})
		return
	}
	if a.tunCleanupUnconfirmed {
		writeJSON(w, http.StatusConflict, errorResponse{Error: errTunCleanup.Error()})
		return
	}
	if mode != a.connectionModeLocked() {
		a.connectionMode = mode
		a.lastError, a.connectionError, a.tunCleanupNote = "", "", ""
		a.cancelConnectionPolicyLocked()
		a.broadcastLocked()
	}
	writeJSON(w, http.StatusOK, a.stateLocked())
}

func (a *Application) startTunCore(ctx context.Context) (startErr error) {
	a.mu.Lock()
	start := a.tunStart
	if start == nil {
		if err := checkTunLauncherPrivilege(); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	if a.core != nil {
		a.mu.Unlock()
		return errors.New("内核已经运行")
	}
	a.connectionError, a.tunCleanupNote = "", ""
	a.mu.Unlock()
	defer func() {
		if startErr != nil {
			isCleanup := errors.Is(startErr, errTunCleanup)
			if !errors.Is(startErr, errConnectionCancelled) || isCleanup {
				a.mu.Lock()
				a.connectionError = startErr.Error()
				if isCleanup {
					a.tunCleanupUnconfirmed = true
					if !a.tunCleanupTarget.valid() {
						var withID tunCleanupIdentityError
						if errors.As(startErr, &withID) && withID.identity.valid() && canRecheckTunNetwork(startErr) {
							a.tunCleanupTarget = withID.identity
							var outcome tunCleanupOutcome
							a.tunCleanupAttributeStop = errors.As(startErr, &outcome) && outcome.status&tunCleanupAdapterPresent != 0
							if outcome.status != 0 && outcome.status&^(tunCleanupAdapterPresent|tunCleanupRoutesPresent) == 0 {
								a.beginDeferredTunCleanupLocked(withID.identity)
							}
						}
					}
				}
				a.broadcastLocked()
				a.mu.Unlock()
			}
		}
	}()
	if ctx.Err() != nil {
		return errConnectionCancelled
	}
	if err := a.checkComponentUpdateRecovery(); err != nil {
		return err
	}
	if p, ok := a.proxy.(recoverableSystemProxy); ok {
		s := p.RecoveryStatus()
		if s.Blocked || s.Pending {
			return errors.New("旧系统代理会话仍待检查，请切回系统代理模式并先完成恢复")
		}
	}
	if err := a.checkLegacyCore(); err != nil {
		return err
	}
	// Inspect is read-only. Do not enter a second connection mode over an
	// unresolved previous launcher-owned proxy session.
	if _, pending, err := a.proxy.Inspect(); pending || err != nil {
		return errors.New("旧系统代理会话仍待检查，请切回系统代理模式并先完成恢复")
	}
	if start == nil {
		// Report missing protected files before configuration/provider work.
		// Native startup verifies the exact protected files again before UAC.
		i, err := openTunInstall()
		if err != nil {
			return err
		}
		i.close()
	}
	profile, source, err := a.readSelectedProfileSource()
	if err != nil {
		return errors.New("无法读取当前配置，请先导入一份 YAML 配置")
	}
	selections, err := a.loadTunSelections(profile, source)
	if err != nil {
		return err
	}
	layers, err := a.loadOverrides()
	if err != nil {
		return errors.New("无法读取配置覆写")
	}
	merged, err := mergeConfigOverrides(source, profile.ID, layers)
	if err != nil {
		return errors.New("无法合并 TUN 配置覆写")
	}
	rules, err := a.loadCustomRules()
	if err != nil {
		return errors.New("无法读取自定义规则")
	}
	merged, err = prepareTunRuleConfig(merged, rules)
	if err != nil {
		return err
	}
	// A mode switch is only allowed while disconnected: there is no system
	// core to borrow here. Validate the exact existing provider caches first,
	// or fetch missing resources at ordinary privilege. The helper receives
	// only an immutable, independently validated snapshot, never user paths.
	if err := preflightTunResourceConfig(merged); err != nil {
		return err
	}
	resourceCtx, cancelResources := context.WithTimeout(ctx, 120*time.Second)
	merged, err = a.prepareTunResources(resourceCtx, merged)
	cancelResources()
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errConnectionCancelled
	}
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return errors.New("无法分配 TUN 会话标识")
	}
	adapter := tunAdapterPrefix + hex.EncodeToString(suffix[:])
	config, resources, err := unpackTunResourceBundle(merged)
	if err != nil {
		return err
	}
	if _, err := renderTunProfileResources(config, adapter, resources); err != nil {
		return err
	}
	if start == nil {
		start = startNativeTun
	}
	process, err := start(ctx, filepath.Join(a.baseDir, "runtime", coreExecutable), adapter, merged)
	if err != nil {
		return err
	}
	process.selections = selections
	var runtime RuntimeConfig
	var panel *panelLifecycleProxy
	panelErr := selections.restore(ctx, process)
	if ctx.Err() != nil {
		panelErr = errConnectionCancelled
	}
	if panelErr == nil {
		runtime, panel, panelErr = a.startTunPanel(process)
		if panelErr != nil {
			panelErr = errors.New("无法打开 TUN 面板监听端口，请检查端口设置")
		}
	}
	if panelErr != nil {
		// Keep ownership until the helper reports its normal cleanup outcome.
		session := &coreSession{profile: profile, tun: process, pid: process.pid, done: make(chan struct{}), ready: true, stopping: true}
		a.mu.Lock()
		a.core, a.corePID = session, process.pid
		a.mu.Unlock()
		go a.watchTunCore(session)
		return errors.Join(panelErr, stopTunCore(session))
	}
	session := &coreSession{profile: profile, tun: process, pid: process.pid, done: make(chan struct{}), ready: true}
	a.liveLogBuffer().Reset()
	a.mu.Lock()
	a.runtime, a.panelProxy = runtime, panel
	a.core, a.corePID = session, process.pid
	a.clearAppliedProfilePending(profile.ID)
	a.broadcastLocked()
	a.mu.Unlock()
	logPort, logSecret := runtime.APIPort, runtime.Secret
	if logPort == 0 || logSecret == "" {
		logPort, logSecret = process.panelPort, process.panelSecret
	}
	if logPort != 0 && logSecret != "" {
		a.startTunLogCollector(session, nodesUpstream{port: logPort, secret: logSecret, mode: connectionModeTun})
	}
	go a.watchTunCore(session)
	return nil
}

func (a *Application) watchTunCore(session *coreSession) {
	<-session.tun.done
	session.stopLogCollector()
	result := session.tun.result()
	session.tun.selections.close()
	a.mu.Lock()
	session.exitErr = result
	var panel *panelLifecycleProxy
	var flushDNS func()
	if a.core == session {
		panel, a.panelProxy = a.panelProxy, nil
		a.runtime = RuntimeConfig{}
		a.core, a.corePID = nil, 0
		if errors.Is(result, errTunCleanup) {
			a.tunCleanupUnconfirmed = true
			a.tunCleanupTarget = tunSessionIdentity{}
			a.tunCleanupMatch = tunAdapterMatch{}
			a.tunCleanupAttributeStop = false
			if session.ready && session.tun.identity.valid() && canRecheckTunNetwork(result) {
				a.tunCleanupTarget = session.tun.identity
				var outcome tunCleanupOutcome
				a.tunCleanupAttributeStop = errors.As(result, &outcome) && outcome.status&tunCleanupAdapterPresent != 0
				if session.stopping && outcome.status != 0 && outcome.status&^(tunCleanupAdapterPresent|tunCleanupRoutesPresent) == 0 {
					a.beginDeferredTunCleanupLocked(session.tun.identity)
				}
			}
		} else {
			a.tunCleanupUnconfirmed = false
			a.tunCleanupTarget = tunSessionIdentity{}
			a.tunCleanupMatch = tunAdapterMatch{}
			a.tunCleanupAttributeStop = false
			a.tunCleanupNote = ""
			flushDNS = a.tunDNSFlushActionLocked()
		}
		if result != nil {
			a.connectionError, a.lastError = result.Error(), result.Error()
		} else if !session.stopping {
			a.connectionError = "TUN 会话已结束，请检查网络环境并手动连接"
			a.lastError = a.connectionError
		} else {
			// Helper confirmed clean teardown (including after an earlier stopTunCore wait timeout).
			a.connectionError, a.lastError = "", ""
		}
		a.cancelConnectionPolicyLocked()
		a.broadcastLocked()
	}
	a.mu.Unlock()
	if flushDNS != nil {
		flushDNS()
	}
	if panel != nil {
		_ = panel.Close()
	}
	session.waitLogCollector(2 * time.Second)
	close(session.done)
}

func stopTunCore(session *coreSession) error {
	session.stopLogCollector()
	session.tun.stop()
	select {
	case <-session.done:
		return session.exitErr
	case <-time.After(tunHelperCleanupWait):
		return tunCleanupError("等待 TUN 辅助程序确认超时；后台仍在等待本次清理结果")
	}
}

func (a *Application) tunDiagnosticsLocked(session *coreSession, failure string) connectionDiagnostics {
	d := connectionDiagnostics{
		Core:   diagnosticCheck{"idle", "TUN 内核未运行"},
		Port:   diagnosticCheck{"idle", "TUN 不开放代理端口；连接后可用受限面板切换节点"},
		Proxy:  diagnosticCheck{"idle", "TUN 不接管 Windows 系统代理"},
		Reason: failure,
	}
	switch {
	case a.tunRuleBootstrapCleanupPendingLocked():
		d.Core = diagnosticCheck{"error", "临时规则下载内核退出待确认，暂时禁止连接"}
		d.Reason = errTunRuleBootstrapPending.Error()
		d.Advice = "仅在确认本次临时进程退出后解除锁止；请等待后手动连接。"
	case a.tunCleanupUnconfirmed:
		if failure == "" {
			d.Reason = errTunCleanup.Error()
		}
		d.Core = diagnosticCheck{"error", "TUN 清理未确认，暂时禁止重新连接"}
		if a.tunCleanupDeferred.valid() {
			d.Advice = "断开后最多后台只读观察 90 秒，确认无残留前继续锁止，不会自动重连。"
		}
		if detail := a.tunCleanupMatch.detail(); detail != "" {
			d.Reason += "。本次复查 · " + detail
		}
		if a.canRecheckTunCleanupLocked() {
			d.addAction("recheck-tun-cleanup", "重新检查清理")
		}
	case a.tunCleanupNote != "" && session == nil:
		d.Core = diagnosticCheck{"ok", "已确认本次 TUN 网卡和路由均无残留"}
		d.Reason = a.tunCleanupNote
	case session != nil && session.stopping:
		d.Core = diagnosticCheck{"pending", "正在等待 TUN 内核及 Windows 网络资源清理结果"}
	case session != nil && session.ready:
		d.Core = diagnosticCheck{"ok", "TUN 适配器和路由已确认"}
	case !fileExists(filepath.Join(a.baseDir, "runtime", coreExecutable)):
		d.Core = diagnosticCheck{"error", "找不到内核文件 runtime/mihomo.exe"}
	case !fileExists(filepath.Join(a.dataDir, "source.yaml")):
		d.addAction("import", "选择 YAML")
	case failure != "":
		d.addAction("retry", "手动连接 TUN")
	}
	return d
}
