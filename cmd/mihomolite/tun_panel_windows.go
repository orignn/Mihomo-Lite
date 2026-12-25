package main

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The public dashboard's old worker caches /ui/index.html. A separate entry
// scope ensures that an existing /ui/ worker cannot bypass the bootstrap.
const tunPanelUIPath = "/tun-panel/"

// Zashboard restores its old active backend and probes it before processing the
// setup URL. A reused UI origin can therefore submit the previous TUN session's
// restricted secret and open an authentication dialog. Reset only that pointer
// before any dashboard script runs; the backend list and UI preferences remain.
// Read the capability from the navigation URL, never from the helper or HTML.
const tunPanelSessionBootstrap = `<script id="mihomolite-tun-session">(()=>{try{
const current=new URL(window.location.href);
if(current.protocol!=="http:"||current.hostname!=="127.0.0.1"||current.hash.split("?")[0]!=="#/setup")return;
const query=new URLSearchParams(current.search);
const hashQuery=current.hash.indexOf("?");
if(hashQuery>=0)new URLSearchParams(current.hash.slice(hashQuery+1)).forEach((value,key)=>query.set(key,value));
if(query.get("hostname")!=="127.0.0.1"||query.get("port")!==current.port||!query.get("secret")||query.get("type")==="dae"||query.get("secondaryPath")||query.get("disableUpgradeCore")!=="1"||query.get("disableTunMode")!=="1")return;
localStorage.removeItem("setup/active-uuid");
}catch{}})();</script>`

func indexASCIICaseInsensitive(haystack []byte, needle string) int {
	n := len(needle)
	if n == 0 {
		return 0
	}
	if n > len(haystack) {
		return -1
	}
	for i := 0; i <= len(haystack)-n; i++ {
		match := true
		for j := 0; j < n; j++ {
			b := haystack[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			c := needle[j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if b != c {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func tunPanelUIHandler(root string) (http.Handler, error) {
	index, err := os.ReadFile(filepath.Join(root, "index.html"))
	if err != nil {
		return nil, err
	}
	// Insert before the first script (including inline scripts) while retaining
	// the document's doctype. Public UI assets on disk are never rewritten.
	position := indexASCIICaseInsensitive(index, "<script")
	if position < 0 {
		position = len(index)
	}
	html := make([]byte, 0, len(index)+len(tunPanelSessionBootstrap))
	html = append(html, index[:position]...)
	html = append(html, tunPanelSessionBootstrap...)
	html = append(html, index[position:]...)
	files := http.FileServer(http.Dir(root))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		cleaned := path.Clean("/" + strings.TrimPrefix(r.URL.Path, "/"))
		// A TUN panel is a live, session-bound UI. Do not let its PWA worker
		// cache an old bootstrap or navigation response on this reused origin.
		// Keep the installed public scripts untouched; block registration both
		// through the bundled loader and through direct/dynamic registration.
		if strings.EqualFold(cleaned, "/registerSW.js") {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			http.ServeContent(w, r, "registerSW.js", time.Time{}, strings.NewReader("/* Service workers are disabled for the local TUN session UI. */"))
			return
		}
		if strings.EqualFold(cleaned, "/sw.js") {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "service worker unavailable for the local TUN session", http.StatusGone)
			return
		}
		if cleaned != "/" && !strings.EqualFold(cleaned, "/index.html") {
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(html))
	}), nil
}

// Static UI runs at ordinary privilege and is never loaded by the elevated core.
func (a *Application) startTunPanel(process *tunProcess) (RuntimeConfig, *panelLifecycleProxy, error) {
	if process.panelPort == 0 || process.panelSecret == "" || !fileExists(filepath.Join(a.dataDir, "ui", "index.html")) {
		return RuntimeConfig{}, nil, nil
	}
	ui, err := tunPanelUIHandler(filepath.Join(a.dataDir, "ui"))
	if err != nil {
		return RuntimeConfig{}, nil, err
	}
	ports, webPort := a.runtimePortSnapshot()
	excluded := fixedPortSet(ports)
	excluded[webPort], excluded[process.panelPort] = true, true
	port, err := selectRuntimePort(ports.Panel, 19090, excluded)
	if err != nil {
		return RuntimeConfig{}, nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return RuntimeConfig{}, nil, err
	}
	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", process.panelPort))
	baseTransport := &http.Transport{Proxy: nil}
	proxy := newPanelReverseProxy(target, process.selections.transport(baseTransport, process.panelSecret))
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, "TUN 面板暂时不可用", http.StatusBadGateway)
	}
	mux := http.NewServeMux()
	mux.Handle(tunPanelUIPath, http.StripPrefix(tunPanelUIPath, ui))
	mux.Handle("/ui/", http.StripPrefix("/ui/", ui))
	mux.Handle("/", proxy)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
	tracker := newTrackedCloseListener(ln)
	p := &panelLifecycleProxy{app: a, target: target, proxy: proxy, transport: baseTransport, tracker: tracker}
	p.server = newPanelHTTPServer(handler)
	go func() {
		if err := p.server.Serve(tracker); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.logger.Error("TUN 面板服务失败")
		}
	}()
	query := url.Values{"hostname": {"127.0.0.1"}, "port": {strconv.Itoa(port)}, "secret": {process.panelSecret}, "disableUpgradeCore": {"1"}, "disableTunMode": {"1"}}
	return RuntimeConfig{APIPort: port, Secret: process.panelSecret, PanelURL: fmt.Sprintf("http://127.0.0.1:%d%s#/setup?%s", port, tunPanelUIPath, query.Encode())}, p, nil
}
