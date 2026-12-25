package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The dashboard manages live proxies/rules/connections directly through the
// core. Only process-lifecycle operations are intercepted for this launcher.
type panelLifecycleProxy struct {
	server    *http.Server
	app       *Application
	target    *url.URL
	proxy     *httputil.ReverseProxy
	transport *http.Transport
	tracker   *trackedCloseListener
}

type trackedCloseListener struct {
	net.Listener
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func newTrackedCloseListener(ln net.Listener) *trackedCloseListener {
	return &trackedCloseListener{Listener: ln, conns: map[net.Conn]struct{}{}}
}

func (l *trackedCloseListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tracked := &trackedCloseConn{Conn: conn, parent: l}
	l.mu.Lock()
	l.conns[tracked] = struct{}{}
	l.mu.Unlock()
	return tracked, nil
}

func (l *trackedCloseListener) closeAll() {
	l.mu.Lock()
	conns := make([]net.Conn, 0, len(l.conns))
	for conn := range l.conns {
		conns = append(conns, conn)
	}
	l.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

type trackedCloseConn struct {
	net.Conn
	parent *trackedCloseListener
	once   sync.Once
}

func (c *trackedCloseConn) Close() error {
	c.once.Do(func() {
		c.parent.mu.Lock()
		delete(c.parent.conns, c)
		c.parent.mu.Unlock()
	})
	return c.Conn.Close()
}

func newPanelReverseProxy(target *url.URL, transport http.RoundTripper) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(target)
	defaultDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		defaultDirector(req)
		req.Host = target.Host
	}
	proxy.Transport = transport
	return proxy
}

func newPanelHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
}

func (a *Application) startPanelLifecycleProxy(runtime RuntimeConfig) (*panelLifecycleProxy, error) {
	target, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", runtime.BackendPort))
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{Proxy: nil}
	p := &panelLifecycleProxy{app: a, target: target, transport: transport}
	p.proxy = newPanelReverseProxy(target, transport)
	p.proxy.ModifyResponse = p.observeConfigResponse
	p.proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		http.Error(w, "核心暂时不可用，请稍后重试", http.StatusBadGateway)
	}
	// Reserve the desired port without racing another process for it.
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(runtime.APIPort))
	if err != nil {
		return nil, err
	}
	p.tracker = newTrackedCloseListener(ln)
	p.server = newPanelHTTPServer(p)
	go func() {
		if err := p.server.Serve(p.tracker); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.logger.Error("面板代理服务失败", "error", err)
		}
	}()
	return p, nil
}

func hasAmbiguousPanelPath(u *url.URL) bool {
	if u == nil {
		return true
	}
	if strings.ContainsAny(u.Path, "\\\x00\r\n") || strings.Contains(u.Path, "//") {
		return true
	}
	escaped := u.EscapedPath()
	lower := strings.ToLower(escaped)
	if strings.Contains(lower, "%25") || strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return true
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func normalizePanelPath(raw string) string {
	cleaned := path.Clean(raw)
	if cleaned != "/" {
		cleaned = strings.TrimRight(cleaned, "/")
	}
	return cleaned
}

// The core does not know saved-library names. A successful full PUT may load
// arbitrary bytes; PATCH only updates live settings and keeps source identity.
func (p *panelLifecycleProxy) observeConfigResponse(response *http.Response) error {
	request := response.Request
	if response.StatusCode < 200 || response.StatusCode >= 300 || request == nil || normalizePanelPath(request.URL.Path) != "/configs" || request.Method != http.MethodPut {
		return nil
	}
	p.app.mu.Lock()
	defer p.app.mu.Unlock()
	if p.app.panelProxy == p && p.app.core != nil {
		p.app.core.profile = profileIdentity{}
		p.app.core.configGeneration++
		p.app.broadcastLocked()
	}
	return nil
}

func (p *panelLifecycleProxy) Close() error {
	if p.tracker != nil {
		_ = p.tracker.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := p.server.Shutdown(ctx)
	if err != nil {
		_ = p.server.Close()
	}
	if p.tracker != nil {
		p.tracker.closeAll()
	}
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
	return err
}

func (p *panelLifecycleProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackHost(r.Host) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if hasAmbiguousPanelPath(r.URL) {
		http.Error(w, "无效路径", http.StatusForbidden)
		return
	}
	cleaned := normalizePanelPath(r.URL.Path)
	if r.Method == http.MethodPost && cleaned == "/restart" {
		p.restart(w, r)
		return
	}
	if r.Method == http.MethodPost && (cleaned == "/upgrade" || strings.HasPrefix(cleaned, "/upgrade/")) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Mihomo Lite 托管核心和面板；请使用发布包或 setup.ps1 更新，不能由面板替换运行文件。"})
		return
	}
	p.proxy.ServeHTTP(w, r)
}

func (p *panelLifecycleProxy) restart(w http.ResponseWriter, r *http.Request) {
	p.app.mu.Lock()
	runtime := p.app.runtime
	p.app.mu.Unlock()
	if !securePanelAuthorization(r, runtime.Secret) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if err := p.app.requestReconnect(); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func securePanelAuthorization(r *http.Request, secret string) bool {
	if secret == "" {
		return false
	}
	got := r.Header.Get("Authorization")
	if len(got) < 8 || got[:7] != "Bearer " {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got[7:]), []byte(secret)) == 1
}
