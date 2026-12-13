package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"sync/atomic"
)

//go:embed tray.html
var trayCardHTML string

//go:embed tray.js
var trayCardJS string

// Only the dedicated WebView receives the per-process key, as a URL fragment
// stripped by the page. A regular loopback browser session cannot request native
// desktop actions. Host, key and invoke are immutable once HTTP starts serving.
type trayCardSession struct {
	host       string
	key        string
	invoke     func(string) error
	window     atomic.Uintptr // published by the owning UI thread while the view is ready
	appearance string         // guarded by Application.mu; empty until the first preference
}

func newTrayCardSession(host string) (*trayCardSession, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	return &trayCardSession{host: host, key: hex.EncodeToString(secret[:])}, nil
}

func (s *trayCardSession) pageURL() string { return "http://" + s.host + "/tray#" + s.key }

func serveTrayCard(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	_, _ = io.WriteString(w, trayCardHTML)
}

func serveTrayCardScript(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_, _ = io.WriteString(w, trayCardJS)
}

func (a *Application) handleTrayCardAction(w http.ResponseWriter, r *http.Request) {
	session := a.trayCard
	keys := r.Header.Values("X-Mihomo-Tray")
	if session == nil || session.key == "" || session.invoke == nil || r.Host != session.host ||
		len(keys) != 1 || subtle.ConstantTimeCompare([]byte(keys[0]), []byte(session.key)) != 1 {
		writeJSON(w, http.StatusForbidden, errorResponse{Error: "仅从系统托盘打开的卡片可以执行桌面操作"})
		return
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, errorResponse{Error: "需要 JSON 请求"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256)
	data, err := io.ReadAll(r.Body)
	var action string
	if err == nil {
		var fields map[string]json.RawMessage
		fields, err = decodeStrictObject(data, map[string]bool{"action": true})
		if err == nil {
			err = json.Unmarshal(fields["action"], &action)
		}
	}
	if err != nil || !validTrayCardAction(action) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "不支持的托盘操作"})
		return
	}
	if err := session.invoke(action); err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Appearance is a management preference, not a native action. Routes applies
// the normal loopback, mutation-marker and same-origin checks without a tray key.
func (a *Application) handleTrayCardAppearance(w http.ResponseWriter, r *http.Request) {
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, errorResponse{Error: "需要 JSON 请求"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256)
	data, err := io.ReadAll(r.Body)
	appearance, initialize, valid := decodeTrayCardAppearance(data)
	if err != nil || !valid {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "托盘外观设置无效"})
		return
	}

	a.mu.Lock()
	session := a.trayCard
	if session != nil && (!initialize || session.appearance == "") && session.appearance != appearance {
		session.appearance = appearance
		a.broadcastLocked()
	}
	a.mu.Unlock()
	if session == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorResponse{Error: "托盘卡片不可用"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeTrayCardAppearance(data []byte) (appearance string, initialize bool, valid bool) {
	fields, err := decodeStrictObject(data, map[string]bool{"appearance": true, "initialize": true})
	if err != nil || json.Unmarshal(fields["appearance"], &appearance) != nil {
		return "", false, false
	}
	if appearance != "system" && appearance != "light" && appearance != "dark" {
		return "", false, false
	}
	switch string(fields["initialize"]) {
	case "", "false":
		return appearance, false, true
	case "true":
		return appearance, true, true
	default:
		return "", false, false
	}
}

func validTrayCardAction(action string) bool {
	switch action {
	case "open-launcher", "open-panel", "hide", "quit":
		return true
	default:
		return false
	}
}
