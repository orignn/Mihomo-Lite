package main

import (
	"io"
	"net/http"
	"strings"
)

const tunCleanupRechecked = "已复查：本次 TUN 网卡与路由均无残留。已解除锁止，未自动重连。"

func (a *Application) canRecheckTunCleanupLocked() bool {
	return a.connectionModeLocked() == connectionModeTun && a.tunCleanupUnconfirmed &&
		a.tunCleanupTarget.valid() && a.core == nil && !a.operation && !a.shuttingDown
}

func (a *Application) handleTunCleanupRecheck(w http.ResponseWriter, r *http.Request) {
	// No adapter name, LUID, or other caller-provided selection is accepted.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1))
	if err != nil || len(body) != 0 || r.URL.RawQuery != "" {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "TUN 清理复查不接受参数"})
		return
	}
	a.mu.Lock()
	if !a.canRecheckTunCleanupLocked() || a.tunCleanupRechecking || r.Context().Err() != nil {
		a.mu.Unlock()
		writeJSON(w, http.StatusConflict, errorResponse{Error: "当前没有可复查的已结束 TUN 会话，或操作正在进行"})
		return
	}
	a.tunCleanupRechecking = true
	a.tunCleanupDeferredClean = 0
	id, probe := a.tunCleanupTarget, a.tunCleanupProbe
	a.mu.Unlock()
	if probe == nil {
		probe = probeTunSessionNetwork
	}
	obs := probe(id)

	a.mu.Lock()
	a.tunCleanupRechecking = false
	if !a.canRecheckTunCleanupLocked() || a.tunCleanupTarget != id || r.Context().Err() != nil {
		a.mu.Unlock()
		writeJSON(w, http.StatusConflict, errorResponse{Error: "复查期间会话状态已变更；未解除锁止"})
		return
	}
	var flushDNS func()
	if obs.status == 0 {
		a.clearTunCleanupLocked(tunCleanupRechecked)
		flushDNS = a.tunDNSFlushActionLocked()
	} else {
		a.tunCleanupAttributeStop = false
		a.tunCleanupMatch = tunAdapterMatch{}
		if obs.status&tunCleanupAdapterPresent != 0 {
			a.tunCleanupMatch = obs.match
		}
		detail := strings.ReplaceAll(obs.status.detail(), "确认期结束前", "本次复查时")
		a.connectionError = tunCleanupError(detail).Error()
		a.lastError = a.connectionError
		if obs.status&^(tunCleanupAdapterPresent|tunCleanupRoutesPresent) == 0 {
			a.beginDeferredTunCleanupLocked(id)
		}
	}
	d := a.tunDiagnosticsLocked(nil, a.connectionError)
	a.broadcastLocked()
	a.mu.Unlock()
	if flushDNS != nil {
		flushDNS()
	}
	writeJSON(w, http.StatusOK, d)
}
