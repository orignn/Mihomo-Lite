package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var errTunRuleContent = errors.New("TUN 规则集内容无效或超过 32 MiB 安全限额")

type tunRuleHTTPStatusError struct{ code int }

func (e *tunRuleHTTPStatusError) Error() string {
	return fmt.Sprintf("TUN 规则集服务器返回 HTTP %d", e.code)
}

// Ordinary-privilege, explicit direct resource acquisition. Ambient process,
// WinInet, and foreign local proxies are never inherited.
func fetchTunRuleResource(ctx context.Context, address string) ([]byte, error) {
	return fetchTunRuleResourceRoute(ctx, address, nil)
}

func (a *Application) fetchTunRuleResource(ctx context.Context, address string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	blocked := a.tunRuleBootstrapCleanupPendingLocked() || a.tunCleanupUnconfirmed || a.shuttingDown || a.core != nil && (a.core.stopping || a.core.tun != nil)
	a.mu.Unlock()
	if blocked {
		return nil, errConnectionCancelled
	}
	// A disconnected TUN start normally has no system core. Reuse an exact
	// validated cache first; this optional route is for ordinary preparatory
	// callers with an actually healthy launcher-owned system session.
	return fetchTunRuleResourceRoute(ctx, address, a.currentSubscriptionProxy())
}

// A supplied owned proxy is the ONLY route for this request: failure must not
// silently turn it into a direct request or use another application's proxy.
func fetchTunRuleResourceRoute(ctx context.Context, address string, proxy *url.URL) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateRemoteDownloadURL(address); err != nil {
		return nil, errors.New("TUN 规则集下载地址无效")
	}
	if proxy != nil {
		port, err := strconv.Atoi(proxy.Port())
		if err != nil || port < 1 || port > 65535 || proxy.Scheme != "http" || proxy.Hostname() != "127.0.0.1" || proxy.User != nil || proxy.Opaque != "" || proxy.RawQuery != "" || proxy.ForceQuery || proxy.Fragment != "" || proxy.Path != "" && proxy.Path != "/" {
			return nil, errors.New("TUN 规则集代理路线无效")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("TUN 规则集下载不可用")
	}
	transport := base.Clone()
	transport.Proxy = nil
	transport.MaxResponseHeaderBytes = 64 << 10
	if proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	} else {
		configureSafeRemoteDialer(transport)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: subscriptionHTTPTransport{transport: transport}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		req.Header.Del("Referer")
		if err := validateRemoteDownloadURL(req.URL.String()); err != nil || len(via) >= 5 || len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("TUN 规则集重定向无效")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("TUN 规则集下载地址无效")
	}
	req.Header.Set("User-Agent", "MihomoLite-TUN")
	req.Header.Set("Accept", "application/octet-stream, application/yaml, text/plain;q=0.9, */*;q=0.1")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("TUN 规则集下载失败，请检查网络后重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &tunRuleHTTPStatusError{code: resp.StatusCode}
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return nil, errTunRuleContent
	}
	if resp.ContentLength > tunBundleMaxResource {
		return nil, errTunRuleContent
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, tunBundleMaxResource+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(data) > tunBundleMaxResource {
		return nil, errTunRuleContent
	}
	if err != nil {
		return nil, errors.New("TUN 规则集读取失败")
	}
	if len(data) == 0 {
		return nil, errTunRuleContent
	}
	return data, nil
}
