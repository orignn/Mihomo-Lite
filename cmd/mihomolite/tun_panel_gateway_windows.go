package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// tunPanelGateway exposes only the panel operations safe for an elevated core.
// Neither its credentials nor its backend credentials are persisted.
type tunPanelGateway struct {
	backendPort   int
	backendSecret string
	port          int
	secret        string
	server        *http.Server
	listener      net.Listener
	tracker       *trackedCloseListener
	proxy         *httputil.ReverseProxy
	transport     *http.Transport
	closeOnce     sync.Once
	closeErr      error
	delaySlots    chan struct{}
	corePID       atomic.Uint32
}

func newTunPanelGateway() (*tunPanelGateway, error) {
	secret, err := randomSecret()
	if err != nil {
		return nil, err
	}
	backendSecret, err := randomSecret()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	// Keep the gateway reservation while selecting the distinct backend port.
	backend, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		listener.Close()
		return nil, err
	}
	backendPort := backend.Addr().(*net.TCPAddr).Port
	if err := backend.Close(); err != nil {
		listener.Close()
		return nil, err
	}
	tracker := newTrackedCloseListener(listener)
	g := &tunPanelGateway{backendPort: backendPort, backendSecret: backendSecret,
		port: listener.Addr().(*net.TCPAddr).Port, secret: secret, listener: listener, tracker: tracker, delaySlots: make(chan struct{}, 4)}
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(backendPort))}
	g.transport = &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return tunPanelCoreDial(ctx, g.backendPort, int(g.corePID.Load()))
	}, ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second}
	g.proxy = &httputil.ReverseProxy{Transport: g.transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
			pr.Out.Header.Set("Authorization", "Bearer "+g.backendSecret)
			pr.Out.Header.Del("Cookie")
			query := pr.Out.URL.Query()
			query.Del("token")
			// Forward only documented stream options; delay options are fixed below.
			safeQuery := make(url.Values)
			if tunPanelStreamPath(pr.In.URL.Path) {
				for _, key := range []string{"interval", "level"} {
					if values := query[key]; len(values) == 1 {
						safeQuery.Set(key, values[0])
					}
				}
			}
			query = safeQuery
			_, proxyDelay := tunPanelNamedPath(pr.In.URL.Path, "/proxies")
			_, groupDelay := tunPanelNamedPath(pr.In.URL.Path, "/group")
			if proxyDelay || groupDelay {
				query = url.Values{"url": {"https://www.gstatic.com/generate_204"}, "timeout": {"5000"}}
			}
			// Mihomo checks the query token before the header for WebSocket requests.
			if tunPanelStreamPath(pr.In.URL.Path) && strings.EqualFold(pr.Out.Header.Get("Upgrade"), "websocket") {
				query.Set("token", g.backendSecret)
			}
			pr.Out.URL.RawQuery = query.Encode()
		}, ModifyResponse: g.filterConfigResponse,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "核心暂时不可用", http.StatusBadGateway)
		},
	}
	g.server = &http.Server{Handler: g, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() { _ = g.server.Serve(tracker) }()
	return g, nil
}

// configure accepts only a trusted, already rendered helper profile. It does not
// authorize any of the other fields in untrusted subscription YAML.
func (g *tunPanelGateway) configure(profile []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(profile, &doc); err != nil {
		return nil, errors.New("无效的 TUN 运行配置")
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("TUN 运行配置必须是映射")
	}
	root, err := materializeConfigRoot(doc.Content[0])
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"external-controller", "external-controller-tls", "external-controller-unix", "external-controller-pipe", "external-doh-server", "external-ui", "external-ui-name", "external-ui-url", "secret"} {
		deleteMapping(root, key)
	}
	setScalar(root, "external-controller", net.JoinHostPort("127.0.0.1", strconv.Itoa(g.backendPort)))
	setScalar(root, "secret", g.backendSecret)
	doc.Content[0] = root
	return yaml.Marshal(&doc)
}

func tunPanelStreamPath(path string) bool {
	// Connections uses the same authenticated WebSocket flow as the other
	// read-only streams. Keep the exact path: per-connection writes stay denied.
	return path == "/connections" || path == "/traffic" || path == "/memory" || path == "/logs"
}

func tunPanelNamedPath(path, prefix string) (named, delay bool) {
	if !strings.HasPrefix(path, prefix+"/") {
		return false, false
	}
	name := strings.TrimPrefix(path, prefix+"/")
	if strings.HasSuffix(name, "/delay") {
		delay = true
		name = strings.TrimSuffix(name, "/delay")
	}
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00\r\n") {
		return false, false
	}
	return true, delay
}

func (g *tunPanelGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackHost(r.Host) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	// Mihomo unescapes route parameters again. Reject decoded percent signs,
	// separators and dot segments before forwarding to avoid ambiguous routes.
	if strings.ContainsAny(r.URL.Path, "%\\\x00\r\n") || strings.Contains(r.URL.EscapedPath(), "%25") {
		http.Error(w, "无效路径", http.StatusForbidden)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "无效查询参数", http.StatusBadRequest)
		return
	}
	authorized := securePanelAuthorization(r, g.secret)
	if !authorized && r.Header.Get("Authorization") == "" && r.Method == http.MethodGet && tunPanelStreamPath(r.URL.Path) {
		tokens := query["token"]
		if len(tokens) == 1 {
			auth := r.Clone(r.Context())
			auth.Header = r.Header.Clone()
			auth.Header.Set("Authorization", "Bearer "+tokens[0])
			authorized = securePanelAuthorization(auth, g.secret)
		}
	}
	if !authorized {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if values, ok := query["interval"]; ok {
		if len(values) != 1 {
			http.Error(w, "无效间隔", 400)
			return
		}
		interval, err := strconv.Atoi(values[0])
		if err != nil || interval < 100 || interval > 60000 {
			http.Error(w, "无效间隔", 400)
			return
		}
	}
	if values, ok := query["level"]; ok {
		if len(values) != 1 || (values[0] != "debug" && values[0] != "info" && values[0] != "warning" && values[0] != "error" && values[0] != "silent") {
			http.Error(w, "无效日志级别", 400)
			return
		}
	}
	namedProxy, proxyDelay := tunPanelNamedPath(r.URL.Path, "/proxies")
	namedGroup, groupDelay := tunPanelNamedPath(r.URL.Path, "/group")
	allowedGet := false
	switch r.URL.Path {
	case "/", "/version", "/configs", "/proxies", "/group", "/rules", "/connections", "/traffic", "/memory", "/logs", "/providers/proxies", "/providers/rules":
		allowedGet = true
	}
	if r.Method == http.MethodGet && (allowedGet || namedProxy || namedGroup) {
		if r.Header.Get("Upgrade") != "" && !tunPanelStreamPath(r.URL.Path) {
			http.Error(w, "禁止升级连接", http.StatusForbidden)
			return
		}
		if proxyDelay || groupDelay {
			select {
			case g.delaySlots <- struct{}{}:
				defer func() { <-g.delaySlots }()
			default:
				http.Error(w, "测速忙碌，请稍后重试", http.StatusTooManyRequests)
				return
			}
		}
		g.proxy.ServeHTTP(w, r)
		return
	}
	if r.Method == http.MethodPut && namedProxy && !proxyDelay && r.Header.Get("Upgrade") == "" {
		body, readErr := io.ReadAll(io.LimitReader(r.Body, 4097))
		if readErr != nil || len(body) > 4096 {
			http.Error(w, "请求过大或读取失败", http.StatusRequestEntityTooLarge)
			return
		}
		fields, decodeErr := decodeStrictObject(body, map[string]bool{"name": true})
		var name string
		if decodeErr != nil || len(fields) != 1 || json.Unmarshal(fields["name"], &name) != nil || !tunPanelSelectionName(name) {
			http.Error(w, "仅允许非空 name 字符串", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		g.proxy.ServeHTTP(w, r)
		return
	}
	http.Error(w, "TUN 面板不允许此操作", http.StatusForbidden)
}

func tunPanelSelectionName(name string) bool {
	if !utf8.ValidString(name) || len(name) > 1024 || strings.TrimSpace(name) == "" {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func (g *tunPanelGateway) filterConfigResponse(response *http.Response) error {
	if response.Request.URL.Path != "/configs" {
		return nil
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return errors.New("无效配置响应")
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return errors.New("无效配置响应")
	}
	// Pinned Mihomo returns config.General, which excludes Controller entirely.
	// Strip these fields as defense against a future expansion of that response.
	for _, key := range []string{"secret", "controller", "external-controller", "external-controller-tls", "external-controller-unix", "external-controller-pipe", "external-ui", "external-ui-name", "external-ui-url"} {
		delete(fields, key)
	}
	data, err = json.Marshal(fields)
	var decoded any
	if err != nil || json.Unmarshal(data, &decoded) != nil || tunPanelContainsSecret(decoded, g.backendSecret) {
		return errors.New("配置响应含受保护凭据")
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	response.ContentLength = int64(len(data))
	response.Header.Set("Content-Length", strconv.Itoa(len(data)))
	response.Header.Del("ETag")
	return nil
}

func tunPanelContainsSecret(value any, secret string) bool {
	switch v := value.(type) {
	case string:
		return strings.Contains(v, secret)
	case map[string]any:
		for key, item := range v {
			if strings.Contains(key, secret) || tunPanelContainsSecret(item, secret) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if tunPanelContainsSecret(item, secret) {
				return true
			}
		}
	}
	return false
}

// ready verifies the authenticated, process-owned backend without the public gateway.
func (g *tunPanelGateway) ready(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(g.backendPort)+"/version", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+g.backendSecret)
	response, err := g.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil || len(data) > 4096 {
		return false
	}
	var version struct {
		Version string `json:"version"`
	}
	return json.Unmarshal(data, &version) == nil && version.Version != ""
}

// closeConnections asks the process-owned core to close active sessions before
// tearing down TUN so Wintun session teardown does not stall on live flows.
// Called only on the helper shutdown path; never exposed through ServeHTTP.
func (g *tunPanelGateway) closeConnections(ctx context.Context) bool {
	if g == nil || g.backendPort == 0 || g.backendSecret == "" || g.transport == nil {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, tunCloseConnectionsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodDelete, "http://127.0.0.1:"+strconv.Itoa(g.backendPort)+"/connections", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+g.backendSecret)
	response, err := g.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return response.StatusCode >= 200 && response.StatusCode < 300
}

// disableTun asks the process-owned core to tear down its Wintun adapter and
// routes cleanly before process termination. It is called only on the helper
// shutdown path and is never exposed through the panel gateway HTTP handler.
func (g *tunPanelGateway) disableTun(ctx context.Context) bool {
	if g == nil || g.backendPort == 0 || g.backendSecret == "" || g.transport == nil {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, tunDisableTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPatch, "http://127.0.0.1:"+strconv.Itoa(g.backendPort)+"/configs", bytes.NewReader([]byte(`{"tun":{"enable":false}}`)))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+g.backendSecret)
	req.Header.Set("Content-Type", "application/json")
	response, err := g.transport.RoundTrip(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return response.StatusCode >= 200 && response.StatusCode < 300
}

func (g *tunPanelGateway) Close() error {
	if g == nil {
		return nil
	}
	g.closeOnce.Do(func() {
		g.closeErr = g.server.Close()
		_ = g.listener.Close() // Also covers Close racing the Serve goroutine's startup.
		g.transport.CloseIdleConnections()
		// Server.Close does not close hijacked WebSockets.
		if g.tracker != nil {
			g.tracker.closeAll()
		}
	})
	return g.closeErr
}
