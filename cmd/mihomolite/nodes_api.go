package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	nodesDelayTestURL     = "https://www.gstatic.com/generate_204"
	nodesDelayTimeoutMS   = "5000"
	nodesMaxBodyBytes     = 8 << 20
	nodesMaxConnections   = 500
	nodesMaxRules         = 3000
	nodesDelayHTTPTimeout = 8 * time.Second
)

var nodesHTTPClient = &http.Client{
	Transport: &http.Transport{Proxy: nil},
	Timeout:   nodesDelayHTTPTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type nodesUpstream struct {
	port                int
	secret              string
	mode                string
	directTunSelections *tunSelectionState
}

func (a *Application) activeNodesUpstream() (nodesUpstream, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.core == nil || !a.core.ready || a.core.stopping {
		return nodesUpstream{}, errors.New("当前未连接内核，请先连接后再查看节点与连接")
	}
	if a.core.tun != nil {
		port, secret := a.runtime.APIPort, a.runtime.Secret
		var directSelections *tunSelectionState
		if port == 0 || secret == "" {
			port, secret = a.core.tun.panelPort, a.core.tun.panelSecret
			directSelections = a.core.tun.selections
		}
		if port == 0 || secret == "" {
			return nodesUpstream{}, errors.New("TUN 节点控制通道尚未就绪")
		}
		return nodesUpstream{port: port, secret: secret, mode: connectionModeTun, directTunSelections: directSelections}, nil
	}
	if a.runtime.BackendPort == 0 || a.runtime.Secret == "" {
		return nodesUpstream{}, errors.New("内核控制接口尚未就绪")
	}
	return nodesUpstream{port: a.runtime.BackendPort, secret: a.runtime.Secret, mode: connectionModeSystem}, nil
}

func (u nodesUpstream) doJSON(ctx context.Context, method, path string, body []byte, timeout time.Duration) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(reqCtx, method, "http://"+loopbackAddr(u.port)+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+u.secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := nodesHTTPClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, nodesMaxBodyBytes+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if len(data) > nodesMaxBodyBytes {
		return resp.StatusCode, nil, errors.New("内核响应超过大小限制")
	}
	return resp.StatusCode, data, nil
}

func validNodesName(name string) bool {
	if name == "" || len(name) > 512 || !utf8.ValidString(name) || strings.TrimSpace(name) == "" {
		return false
	}
	if name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00\r\n") {
		return false
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

type nodesProxyItem struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Delay int    `json:"delay"`
}

type nodesProxyGroup struct {
	Name      string           `json:"name"`
	Type      string           `json:"type"`
	Now       string           `json:"now"`
	CanSelect bool             `json:"canSelect"`
	All       []nodesProxyItem `json:"all"`
}

type nodesProxiesResponse struct {
	Mode   string            `json:"mode"`
	Groups []nodesProxyGroup `json:"groups"`
}

type rawMihomoProxy struct {
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Now     string   `json:"now"`
	All     []string `json:"all"`
	History []struct {
		Delay int `json:"delay"`
	} `json:"history"`
}

func latestMihomoDelay(p rawMihomoProxy) int {
	for i := len(p.History) - 1; i >= 0; i-- {
		if p.History[i].Delay > 0 {
			return p.History[i].Delay
		}
	}
	return 0
}

func isMihomoGroupType(kind string) bool {
	switch strings.ToLower(kind) {
	case "selector", "urltest", "fallback", "loadbalance", "relay":
		return true
	default:
		return false
	}
}

func (a *Application) handleNodesProxies(w http.ResponseWriter, r *http.Request) {
	upstream, err := a.activeNodesUpstream()
	if err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	status, raw, err := upstream.doJSON(r.Context(), http.MethodGet, "/proxies", nil, 5*time.Second)
	if err != nil || status != http.StatusOK {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "无法读取当前策略组与节点列表"})
		return
	}
	var payload struct {
		Proxies map[string]rawMihomoProxy `json:"proxies"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "内核返回的节点数据格式无效"})
		return
	}
	orderIndex := map[string]int{}
	if global, ok := payload.Proxies["GLOBAL"]; ok {
		for idx, member := range global.All {
			orderIndex[member] = idx
		}
	}
	groupNames := make([]string, 0, len(payload.Proxies))
	for name, entry := range payload.Proxies {
		if name == "GLOBAL" || len(entry.All) == 0 || !isMihomoGroupType(entry.Type) {
			continue
		}
		groupNames = append(groupNames, name)
	}
	sort.Slice(groupNames, func(i, j int) bool {
		aName, bName := groupNames[i], groupNames[j]
		if aName == unifiedProxyName {
			return true
		}
		if bName == unifiedProxyName {
			return false
		}
		ai, aok := orderIndex[aName]
		bi, bok := orderIndex[bName]
		if aok && bok && ai != bi {
			return ai < bi
		}
		if aok != bok {
			return aok
		}
		return aName < bName
	})
	groups := make([]nodesProxyGroup, 0, len(groupNames))
	for _, name := range groupNames {
		entry := payload.Proxies[name]
		items := make([]nodesProxyItem, 0, len(entry.All))
		for _, member := range entry.All {
			detail := payload.Proxies[member]
			items = append(items, nodesProxyItem{
				Name:  member,
				Type:  detail.Type,
				Delay: latestMihomoDelay(detail),
			})
		}
		groups = append(groups, nodesProxyGroup{
			Name:      name,
			Type:      entry.Type,
			Now:       entry.Now,
			CanSelect: strings.EqualFold(entry.Type, "Selector"),
			All:       items,
		})
	}
	writeJSON(w, http.StatusOK, nodesProxiesResponse{Mode: upstream.mode, Groups: groups})
}

func (a *Application) handleNodesSelect(w http.ResponseWriter, r *http.Request) {
	upstream, err := a.activeNodesUpstream()
	if err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "无法读取切换节点请求"})
		return
	}
	fields, err := decodeStrictObject(raw, map[string]bool{"group": true, "name": true})
	var group, name string
	if err == nil {
		err = json.Unmarshal(fields["group"], &group)
	}
	if err == nil {
		err = json.Unmarshal(fields["name"], &name)
	}
	if err != nil || !validNodesName(group) || !validNodesName(name) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "策略组或节点名称无效"})
		return
	}
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, errorResponse{Error: "无法编码切换请求"})
		return
	}
	path := "/proxies/" + url.PathEscape(group)
	status, _, err := upstream.doJSON(r.Context(), http.MethodPut, path, body, 5*time.Second)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "无法切换节点，请确认内核正在运行"})
		return
	}
	if status == http.StatusForbidden && upstream.mode == connectionModeTun && strings.Contains(group, "%") {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "TUN 模式暂不支持切换名称含 % 的策略组"})
		return
	}
	if status == http.StatusBadRequest || status == http.StatusNotFound {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "策略组或目标节点不可选，请刷新后重试"})
		return
	}
	if status < 200 || status >= 300 {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: fmt.Sprintf("切换节点失败（HTTP %d）", status)})
		return
	}
	if s := upstream.directTunSelections; s != nil && tunSelectionGroup(group) && tunPanelSelectionName(name) {
		s.mu.Lock()
		if !s.closed {
			_ = s.save(group, name)
		}
		s.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]string{"group": group, "name": name})
}

func (a *Application) handleNodesDelay(w http.ResponseWriter, r *http.Request) {
	upstream, err := a.activeNodesUpstream()
	if err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "无法读取测速请求"})
		return
	}
	fields, err := decodeStrictObject(raw, map[string]bool{"kind": true, "name": true})
	var kind, name string
	if err == nil {
		err = json.Unmarshal(fields["kind"], &kind)
	}
	if err == nil {
		err = json.Unmarshal(fields["name"], &name)
	}
	if err != nil || (kind != "proxy" && kind != "group") || !validNodesName(name) {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "测速参数无效"})
		return
	}
	q := url.Values{"url": {nodesDelayTestURL}, "timeout": {nodesDelayTimeoutMS}}.Encode()
	prefix := "/proxies/"
	if kind == "group" {
		prefix = "/group/"
	}
	path := prefix + url.PathEscape(name) + "/delay?" + q
	status, data, err := upstream.doJSON(r.Context(), http.MethodGet, path, nil, nodesDelayHTTPTimeout)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "测速请求超时或内核暂不可用"})
		return
	}
	if status == http.StatusTooManyRequests {
		writeJSON(w, http.StatusTooManyRequests, errorResponse{Error: "测速忙碌，请稍后重试"})
		return
	}
	if status == http.StatusForbidden && upstream.mode == connectionModeTun && strings.Contains(name, "%") {
		writeJSON(w, http.StatusBadRequest, errorResponse{Error: "TUN 模式暂不支持测速名称含 % 的节点或策略组"})
		return
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusBadGateway || status == http.StatusInternalServerError {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: fmt.Sprintf("测速失败（内核返回 HTTP %d）", status)})
		return
	}
	if kind == "proxy" {
		if status != http.StatusOK {
			writeJSON(w, http.StatusOK, map[string]any{"kind": "proxy", "name": name, "delay": 0})
			return
		}
		var out struct {
			Delay int `json:"delay"`
		}
		if err := json.Unmarshal(data, &out); err != nil {
			writeJSON(w, http.StatusBadGateway, errorResponse{Error: "无法解析测速结果"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"kind": "proxy", "name": name, "delay": max(0, out.Delay)})
		return
	}
	if status != http.StatusOK {
		writeJSON(w, http.StatusOK, map[string]any{"kind": "group", "name": name, "delays": map[string]int{}})
		return
	}
	var rawDelays map[string]int
	if err := json.Unmarshal(data, &rawDelays); err != nil {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "无法解析整组测速结果"})
		return
	}
	clean := make(map[string]int, len(rawDelays))
	for node, d := range rawDelays {
		if d > 0 {
			clean[node] = d
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": "group", "name": name, "delays": clean})
}

type nodesConnectionItem struct {
	ID          string   `json:"id"`
	Host        string   `json:"host"`
	Port        string   `json:"port"`
	Network     string   `json:"network"`
	Process     string   `json:"process"`
	Rule        string   `json:"rule"`
	RulePayload string   `json:"rulePayload"`
	Chains      []string `json:"chains"`
	Upload      int64    `json:"upload"`
	Download    int64    `json:"download"`
	Start       string   `json:"start"`
}

type nodesConnectionsResponse struct {
	Mode          string                `json:"mode"`
	UploadTotal   int64                 `json:"uploadTotal"`
	DownloadTotal int64                 `json:"downloadTotal"`
	Count         int                   `json:"count"`
	Truncated     bool                  `json:"truncated"`
	Groups        []string              `json:"groups"`
	Connections   []nodesConnectionItem `json:"connections"`
}

func (a *Application) handleNodesConnections(w http.ResponseWriter, r *http.Request) {
	upstream, err := a.activeNodesUpstream()
	if err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	status, raw, err := upstream.doJSON(r.Context(), http.MethodGet, "/connections", nil, 5*time.Second)
	if err != nil || status != http.StatusOK {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "无法读取当前连接信息"})
		return
	}
	var payload struct {
		UploadTotal   int64 `json:"uploadTotal"`
		DownloadTotal int64 `json:"downloadTotal"`
		Connections   []struct {
			ID       string `json:"id"`
			Metadata struct {
				Network         string `json:"network"`
				Host            string `json:"host"`
				DestinationIP   string `json:"destinationIP"`
				DestinationPort string `json:"destinationPort"`
				Process         string `json:"process"`
				ProcessPath     string `json:"processPath"`
			} `json:"metadata"`
			Upload      int64    `json:"upload"`
			Download    int64    `json:"download"`
			Start       string   `json:"start"`
			Chains      []string `json:"chains"`
			Rule        string   `json:"rule"`
			RulePayload string   `json:"rulePayload"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "内核返回的连接数据格式无效"})
		return
	}
	total := len(payload.Connections)
	groupSet := map[string]bool{}
	items := make([]nodesConnectionItem, 0, min(total, nodesMaxConnections))
	for _, c := range payload.Connections {
		host := strings.TrimSpace(c.Metadata.Host)
		if host == "" {
			host = strings.TrimSpace(c.Metadata.DestinationIP)
		}
		proc := strings.TrimSpace(c.Metadata.Process)
		if proc == "" && c.Metadata.ProcessPath != "" {
			proc = filepath.Base(strings.ReplaceAll(c.Metadata.ProcessPath, "\\", "/"))
		}
		// Mihomo returns chains as [outbound, ..., ruleGroup]; reverse for intuitive
		// "RuleGroup -> ... -> Outbound" reading order.
		chains := make([]string, len(c.Chains))
		for i := range c.Chains {
			ch := c.Chains[len(c.Chains)-1-i]
			chains[i] = ch
			if ch != "" {
				groupSet[ch] = true
			}
		}
		items = append(items, nodesConnectionItem{
			ID:          c.ID,
			Host:        host,
			Port:        c.Metadata.DestinationPort,
			Network:     strings.ToLower(c.Metadata.Network),
			Process:     proc,
			Rule:        c.Rule,
			RulePayload: c.RulePayload,
			Chains:      chains,
			Upload:      c.Upload,
			Download:    c.Download,
			Start:       c.Start,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Start != items[j].Start {
			return items[i].Start > items[j].Start
		}
		return items[i].ID > items[j].ID
	})
	truncated := len(items) > nodesMaxConnections
	if truncated {
		items = items[:nodesMaxConnections]
	}
	groups := make([]string, 0, len(groupSet))
	for g := range groupSet {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	writeJSON(w, http.StatusOK, nodesConnectionsResponse{
		Mode:          upstream.mode,
		UploadTotal:   payload.UploadTotal,
		DownloadTotal: payload.DownloadTotal,
		Count:         total,
		Truncated:     truncated,
		Groups:        groups,
		Connections:   items,
	})
}

type nodesLogsResponse struct {
	Mode      string             `json:"mode"`
	LatestSeq uint64             `json:"latestSeq"`
	Reset     bool               `json:"reset"`
	Entries   []coreLiveLogEntry `json:"entries"`
}

func (a *Application) handleNodesLogs(w http.ResponseWriter, r *http.Request) {
	upstream, err := a.activeNodesUpstream()
	if err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	var since uint64
	if rawSince := strings.TrimSpace(r.URL.Query().Get("since")); rawSince != "" {
		parsed, parseErr := strconv.ParseUint(rawSince, 10, 64)
		if parseErr != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "无效的日志游标参数"})
			return
		}
		since = parsed
	}
	limit := coreLiveLogDefaultLimit
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		parsed, parseErr := strconv.Atoi(rawLimit)
		if parseErr != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, errorResponse{Error: "无效的日志条数上限"})
			return
		}
		limit = min(parsed, coreLiveLogCapacity)
	}
	entries, latestSeq, reset := a.liveLogBuffer().Snapshot(since, limit)
	writeJSON(w, http.StatusOK, nodesLogsResponse{
		Mode:      upstream.mode,
		LatestSeq: latestSeq,
		Reset:     reset,
		Entries:   entries,
	})
}

type nodesRuleItem struct {
	Index   int    `json:"index"`
	Type    string `json:"type"`
	Payload string `json:"payload"`
	Proxy   string `json:"proxy"`
	Size    int    `json:"size,omitempty"`
}

type nodesRulesResponse struct {
	Mode      string          `json:"mode"`
	Total     int             `json:"total"`
	Matched   int             `json:"matched"`
	Truncated bool            `json:"truncated"`
	Types     []string        `json:"types"`
	Proxies   []string        `json:"proxies"`
	Rules     []nodesRuleItem `json:"rules"`
}

func (a *Application) handleNodesRules(w http.ResponseWriter, r *http.Request) {
	upstream, err := a.activeNodesUpstream()
	if err != nil {
		writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
		return
	}
	status, raw, err := upstream.doJSON(r.Context(), http.MethodGet, "/rules", nil, 5*time.Second)
	if err != nil || status != http.StatusOK {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "无法读取当前内核规则列表"})
		return
	}
	var payload struct {
		Rules []struct {
			Type    string `json:"type"`
			Payload string `json:"payload"`
			Proxy   string `json:"proxy"`
			Size    int    `json:"size"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeJSON(w, http.StatusBadGateway, errorResponse{Error: "内核返回的规则数据格式无效"})
		return
	}
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	typeFilter := strings.TrimSpace(r.URL.Query().Get("type"))
	proxyFilter := strings.TrimSpace(r.URL.Query().Get("proxy"))

	typeSet := map[string]bool{}
	proxySet := map[string]bool{}
	matched := 0
	items := make([]nodesRuleItem, 0, min(len(payload.Rules), nodesMaxRules))
	for i, rule := range payload.Rules {
		rType := strings.TrimSpace(rule.Type)
		rPayload := strings.TrimSpace(rule.Payload)
		rProxy := strings.TrimSpace(rule.Proxy)
		if rType != "" {
			typeSet[rType] = true
		}
		if rProxy != "" {
			proxySet[rProxy] = true
		}
		if typeFilter != "" && !strings.EqualFold(rType, typeFilter) {
			continue
		}
		if proxyFilter != "" && rProxy != proxyFilter {
			continue
		}
		if query != "" {
			if !strings.Contains(strings.ToLower(rType), query) &&
				!strings.Contains(strings.ToLower(rPayload), query) &&
				!strings.Contains(strings.ToLower(rProxy), query) {
				continue
			}
		}
		matched++
		if len(items) < nodesMaxRules {
			items = append(items, nodesRuleItem{
				Index:   i + 1,
				Type:    rType,
				Payload: rPayload,
				Proxy:   rProxy,
				Size:    rule.Size,
			})
		}
	}
	types := make([]string, 0, len(typeSet))
	for t := range typeSet {
		types = append(types, t)
	}
	sort.Strings(types)
	proxies := make([]string, 0, len(proxySet))
	for p := range proxySet {
		proxies = append(proxies, p)
	}
	sort.Strings(proxies)
	writeJSON(w, http.StatusOK, nodesRulesResponse{
		Mode:      upstream.mode,
		Total:     len(payload.Rules),
		Matched:   matched,
		Truncated: matched > len(items),
		Types:     types,
		Proxies:   proxies,
		Rules:     items,
	})
}
