package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

var (
	tunDNSAPI                  = windows.NewLazySystemDLL("dnsapi.dll")
	tunDnsFlushResolverCacheFn = tunDNSAPI.NewProc("DnsFlushResolverCache")
)

// flushTunDNSCacheWindows asks the Windows DNS Client service to drop cached
// fake-IP (198.18.x.x) answers after a TUN session finishes cleanup. It is
// strictly best-effort and never alters cleanup or lock semantics.
func flushTunDNSCacheWindows() error {
	if err := tunDnsFlushResolverCacheFn.Find(); err != nil {
		return err
	}
	r1, _, err := tunDnsFlushResolverCacheFn.Call()
	if r1 == 0 {
		if err != nil && err != windows.ERROR_SUCCESS {
			return err
		}
		return errors.New("DnsFlushResolverCache returned 0")
	}
	return nil
}

// tunDNSFlushActionLocked returns a lock-free best-effort callback to flush the
// Windows DNS cache after TUN network cleanup is confirmed. Isolated tests with
// synthetic tunStart/tunCleanupProbe seams do not touch the host resolver cache
// unless they explicitly install tunDNSFlush.
func (a *Application) tunDNSFlushActionLocked() func() {
	if a.tunDNSFlush != nil {
		fn := a.tunDNSFlush
		return func() {
			_ = fn()
		}
	}
	if a.tunStart != nil || a.tunCleanupProbe != nil {
		return nil
	}
	logger := a.logger
	return func() {
		if err := flushTunDNSCacheWindows(); err != nil && logger != nil {
			logger.Warn("TUN 断开后刷新系统 DNS 缓存失败", "error", err)
		}
	}
}
