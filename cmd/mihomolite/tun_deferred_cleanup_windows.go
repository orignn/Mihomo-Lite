package main

import (
	"context"
	"time"
)

const (
	tunDeferredCleanupWait = 90 * time.Second
	tunDeferredCleanupPoll = 500 * time.Millisecond
	tunCleanupObserved     = "后台复查已确认：本次 TUN 网卡与路由均无残留。已解除锁止，未自动重连。"
)

func (a *Application) beginDeferredTunCleanupLocked(id tunSessionIdentity) {
	if a.lifecycleContext == nil || a.lifecycleContext.Err() != nil || a.shuttingDown || !id.valid() || a.tunCleanupDeferred.valid() {
		return
	}
	a.tunCleanupDeferred = id
	a.tunCleanupDeferredClean = 0
	ctx, cancel := context.WithTimeout(a.lifecycleContext, tunDeferredCleanupWait)
	go func() {
		defer cancel()
		ticker := time.NewTicker(tunDeferredCleanupPoll)
		defer ticker.Stop()
		a.waitDeferredTunCleanup(ctx, id, ticker.C)
	}()
}

func (a *Application) waitDeferredTunCleanup(ctx context.Context, id tunSessionIdentity, ticks <-chan time.Time) {
	defer func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tunCleanupDeferred == id {
			a.tunCleanupDeferred = tunSessionIdentity{}
			a.tunCleanupDeferredClean = 0
			a.broadcastLocked()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok || !a.observeDeferredTunCleanup(ctx, id) {
				return
			}
		}
	}
}

// Continue only while this exact eligible session remains locked. Each tick
// shares the manual probe lock and has no access to elevation or network writes.
func (a *Application) observeDeferredTunCleanup(ctx context.Context, id tunSessionIdentity) bool {
	a.mu.Lock()
	if !a.deferredTunCleanupCurrentLocked(ctx, id) {
		a.mu.Unlock()
		return false
	}
	if a.tunCleanupRechecking || !a.canRecheckTunCleanupLocked() {
		a.tunCleanupDeferredClean = 0
		a.mu.Unlock()
		return true
	}
	a.tunCleanupRechecking = true
	probe := a.tunCleanupProbe
	a.mu.Unlock()
	if probe == nil {
		probe = probeTunSessionNetwork
	}
	obs := probe(id)
	a.mu.Lock()
	a.tunCleanupRechecking = false
	if !a.deferredTunCleanupCurrentLocked(ctx, id) {
		a.mu.Unlock()
		return false
	}
	if !a.canRecheckTunCleanupLocked() || obs.status != 0 {
		a.tunCleanupDeferredClean = 0
		a.mu.Unlock()
		return true
	}
	a.tunCleanupDeferredClean++
	if a.tunCleanupDeferredClean < 2 {
		a.mu.Unlock()
		return true
	}
	a.clearTunCleanupLocked(tunCleanupObserved)
	flushDNS := a.tunDNSFlushActionLocked()
	a.broadcastLocked()
	a.mu.Unlock()
	if flushDNS != nil {
		flushDNS()
	}
	return false
}

func (a *Application) deferredTunCleanupCurrentLocked(ctx context.Context, id tunSessionIdentity) bool {
	return ctx.Err() == nil && !a.shuttingDown && a.connectionModeLocked() == connectionModeTun &&
		a.tunCleanupUnconfirmed && a.tunCleanupDeferred == id && a.tunCleanupTarget == id
}

func (a *Application) clearTunCleanupLocked(note string) {
	if a.lastError == a.connectionError {
		a.lastError = ""
	}
	a.tunCleanupUnconfirmed = false
	a.tunCleanupTarget = tunSessionIdentity{}
	a.tunCleanupDeferred = tunSessionIdentity{}
	a.tunCleanupDeferredClean = 0
	a.tunCleanupAttributeStop = false
	a.tunCleanupMatch = tunAdapterMatch{}
	a.connectionError = ""
	a.tunCleanupNote = note
}
