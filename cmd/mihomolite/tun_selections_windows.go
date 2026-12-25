package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const tunSelectionMaxBytes = 1 << 20

// Selections live at ordinary privilege, separately for each saved profile.
// Never enable the elevated core's persistent cache or pass it user paths.
type tunSelectionState struct {
	mu      sync.Mutex
	path    string
	choices map[string]string
	closed  bool
}

type tunSelectionDocument struct {
	Version    int               `json:"version"`
	Selections map[string]string `json:"selections"`
}

func (a *Application) loadTunSelections(profile profileIdentity, source []byte) (*tunSelectionState, error) {
	key := profile.ID
	if key == "" {
		digest := sha256.Sum256(source)
		key = "legacy-" + hex.EncodeToString(digest[:])
	} else if !validProfileID(key) {
		return nil, errors.New("无效的 TUN 配置标识")
	}
	s := &tunSelectionState{path: filepath.Join(a.dataDir, "tun-selections", key+".json"), choices: make(map[string]string)}
	if checkBackupPath(s.path) != nil {
		return nil, errors.New("TUN 节点选择记录路径不安全")
	}
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, errors.New("无法读取 TUN 节点选择记录")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > tunSelectionMaxBytes {
		return nil, errors.New("无效的 TUN 节点选择记录")
	}
	raw, err := io.ReadAll(io.LimitReader(f, tunSelectionMaxBytes+1))
	if err != nil || len(raw) > tunSelectionMaxBytes {
		return nil, errors.New("无法读取 TUN 节点选择记录")
	}
	fields, err := decodeStrictObject(raw, map[string]bool{"version": true, "selections": true})
	var doc tunSelectionDocument
	if err != nil || len(fields) != 2 || json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || doc.Selections == nil || len(doc.Selections) > tunMaxGroups+1 {
		return nil, errors.New("无效的 TUN 节点选择记录；原文件已保留")
	}
	for group, name := range doc.Selections {
		if !tunSelectionGroup(group) || !tunPanelSelectionName(name) {
			return nil, errors.New("无效的 TUN 节点选择记录；原文件已保留")
		}
	}
	s.choices = doc.Selections
	return s, nil
}

func tunSelectionGroup(group string) bool {
	return tunPanelSelectionName(group) && group != "." && group != ".." && !strings.ContainsAny(group, "/%\\")
}

// Called before the next connection can begin. An old in-flight response must
// not overwrite a newer session's choices after the helper has exited.
func (s *tunSelectionState) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *tunSelectionState) save(group, name string) error {
	next := make(map[string]string, len(s.choices)+1)
	for k, v := range s.choices {
		next[k] = v
	}
	next[group] = name
	if len(next) > tunMaxGroups+1 {
		return errors.New("TUN 节点选择记录超过限制")
	}
	raw, err := json.Marshal(tunSelectionDocument{Version: 1, Selections: next})
	if err != nil || len(raw)+1 > tunSelectionMaxBytes {
		return errors.New("TUN 节点选择记录超过限制")
	}
	if checkBackupPath(s.path) != nil {
		return errors.New("TUN 节点选择记录路径不安全")
	}
	if err := atomicWrite(s.path, append(raw, '\n'), 0600); err != nil {
		return errors.New("无法保存 TUN 节点选择记录")
	}
	s.choices = next
	return nil
}

type tunSelectionTransport struct {
	state  *tunSelectionState
	base   http.RoundTripper
	secret string
}

func (s *tunSelectionState) transport(base http.RoundTripper, secret string) http.RoundTripper {
	if s == nil {
		return base
	}
	return &tunSelectionTransport{state: s, base: base, secret: secret}
}

// Persist only authenticated, successful selector writes, before acknowledging
// them to the UI. Serialize writes through the core and disk in the same order.
func (t *tunSelectionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	named, delay := tunPanelNamedPath(r.URL.Path, "/proxies")
	if r.Method != http.MethodPut || r.Body == nil || !named || delay || !securePanelAuthorization(r, t.secret) {
		return t.base.RoundTrip(r)
	}
	group := strings.TrimPrefix(r.URL.Path, "/proxies/")
	body, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil {
		return nil, errors.New("无法读取节点选择请求")
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	fields, decodeErr := decodeStrictObject(body, map[string]bool{"name": true})
	var name string
	if len(body) > 4096 || decodeErr != nil || len(fields) != 1 || json.Unmarshal(fields["name"], &name) != nil || !tunPanelSelectionName(name) || !tunSelectionGroup(group) {
		return t.base.RoundTrip(r)
	}
	s := t.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("TUN 节点选择会话已结束")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	response, err := t.base.RoundTrip(r.Clone(ctx))
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	_ = response.Body.Close()
	if readErr != nil || len(data) > 64<<10 {
		return nil, errors.New("无效的节点选择响应")
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	response.ContentLength = int64(len(data))
	response.Header.Set("Content-Length", strconv.Itoa(len(data)))
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if err := s.save(group, name); err != nil {
			_ = response.Body.Close()
			data := []byte(`{"message":"节点已切换，但无法保存 TUN 节点选择；下次连接可能无法恢复"}`)
			response.StatusCode = http.StatusInternalServerError
			response.Status = "500 Internal Server Error"
			response.Body = io.NopCloser(bytes.NewReader(data))
			response.ContentLength = int64(len(data))
			response.Header.Set("Content-Type", "application/json")
			response.Header.Set("Content-Length", strconv.Itoa(len(data)))
		}
	}
	return response, nil
}

// Reapply only still-existing group/member pairs through the same restricted
// gateway used by the UI. No YAML rewriting, controller credentials or paths
// cross the privilege boundary. Finish before publishing the ready panel URL.
func (s *tunSelectionState) restore(ctx context.Context, process *tunProcess) error {
	if s == nil || len(s.choices) == 0 {
		return nil
	}
	if process.panelPort == 0 || process.panelSecret == "" {
		return errors.New("无法恢复 TUN 节点选择：受限面板未就绪")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	request := func(method, path string, body []byte) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:"+strconv.Itoa(process.panelPort)+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Authorization", "Bearer "+process.panelSecret)
		r.Header.Set("Content-Type", "application/json")
		return client.Do(r)
	}
	groups := make([]string, 0, len(s.choices))
	for group := range s.choices {
		groups = append(groups, group)
	}
	sort.Strings(groups)
	restored := make(map[string]string)
	for _, group := range groups {
		name := s.choices[group]
		// Fetch only saved groups: include-all groups can make the complete
		// /proxies snapshot much larger than the permitted source profile.
		path := "/proxies/" + url.PathEscape(group)
		response, err := request(http.MethodGet, path, nil)
		if err != nil {
			return errors.New("无法恢复 TUN 节点选择：读取策略失败")
		}
		// Projected names are at most 128 bytes and group membership is
		// bounded by nodes/groups; 8 MiB covers JSON escaping plus metadata.
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, (8<<20)+1))
		_ = response.Body.Close()
		if response.StatusCode == http.StatusNotFound {
			continue
		}
		var current struct {
			All  []string `json:"all"`
			Type string   `json:"type"`
		}
		if response.StatusCode != 200 || readErr != nil || len(raw) > 8<<20 || json.Unmarshal(raw, &current) != nil {
			return errors.New("无法恢复 TUN 节点选择：无效的策略响应")
		}
		if current.Type != "Selector" && current.Type != "URLTest" && current.Type != "Fallback" {
			continue // A same-name group may no longer be selectable after an update.
		}
		found := false
		for _, member := range current.All {
			if member == name {
				found = true
				break
			}
		}
		if !found {
			continue
		} // Subscription updates may legitimately remove a node.
		body, _ := json.Marshal(map[string]string{"name": name})
		result, err := request(http.MethodPut, "/proxies/"+url.PathEscape(group), body)
		if err != nil {
			return errors.New("无法恢复 TUN 节点选择：应用策略失败")
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(result.Body, 4096))
		_ = result.Body.Close()
		if result.StatusCode < 200 || result.StatusCode >= 300 {
			return errors.New("无法恢复 TUN 节点选择：后端拒绝策略；已停止本次连接")
		}
		restored[group] = name
	}
	// Drop obsolete pairs from memory so subsequent writes cannot fill the bounded
	// record with removed groups. Do not rewrite the on-disk file during startup.
	s.choices = restored
	return nil
}
