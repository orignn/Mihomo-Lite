package main

import (
	"context"
	"errors"
	"io"
	"net/http"
)

var errTunSetupCancelled = errors.New("已取消 TUN 组件安装／修复；未连接 TUN")

const tunSetupReady = "TUN 组件已就绪，未启动 TUN。请在需要时点击「连接 TUN」。"

func (a *Application) canRepairTunLocked() bool {
	return a.connectionModeLocked() == connectionModeTun && a.core == nil && !a.operation && !a.shuttingDown &&
		(a.lifecycleContext == nil || a.lifecycleContext.Err() == nil) &&
		!a.connectionPolicy.wanted && !a.connectionPolicy.waiting && !a.connectionPolicy.attempting && !a.connectionPolicy.disconnectPending &&
		!a.backupRecoveryBlocked && !a.tunCleanupUnconfirmed && !a.tunCleanupRechecking && !a.tunRuleBootstrapCleanupPendingLocked()
}

func (a *Application) handleTunSetup(w http.ResponseWriter, r *http.Request) {
	// This route accepts no paths, release identifiers, arguments, or keys.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1))
	if err != nil || len(body) != 0 || r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "TUN 组件安装／修复不接受参数"})
		return
	}
	a.mu.Lock()
	if !a.canRepairTunLocked() || r.Context().Err() != nil {
		a.mu.Unlock()
		writeJSON(w, http.StatusConflict, errorResponse{Error: "请切换到 TUN 模式、断开连接并等待当前操作或清理结束"})
		return
	}
	a.tunSetupRunning = true
	if err = a.beginLocked(); err != nil {
		a.tunSetupRunning = false
		a.mu.Unlock()
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	repair := a.tunRepair
	a.mu.Unlock()
	if repair == nil {
		repair = repairNativeTunComponents
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if a.lifecycleContext != nil {
		stop := context.AfterFunc(a.lifecycleContext, cancel)
		defer stop()
	}
	// The native repair waits for every process it has launched even if the
	// request is canceled. Keep the App operation reserved until that settles.
	err = repair(ctx)
	a.mu.Lock()
	a.tunSetupRunning = false
	if err == nil {
		if a.connectionError == errTunInstall.Error() {
			a.connectionError = ""
		}
		if a.lastError == errTunInstall.Error() {
			a.lastError = ""
		}
	}
	if errors.Is(err, errTunSetupCancelled) {
		a.finishLocked(nil)
	} else {
		a.finishLocked(err)
	}
	a.mu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Message string `json:"message"`
	}{tunSetupReady})
}
