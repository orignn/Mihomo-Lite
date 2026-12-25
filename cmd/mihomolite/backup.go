package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	maxBackupJSONBytes       = 64 << 20
	maxBackupProfiles        = 100
	maxBackupYAMLBytes       = 4 << 20
	maxBackupRules           = 1000
	maxBackupRulesBytes      = 1 << 20
	maxBackupJournalEntries  = 700
	profileArchiveTokenBytes = 16
	legacyBackupScope        = "导出包含已保存的配置、订阅元数据、自定义规则及存在的上一版 YAML；不包含本地设置（导入时仅同步当前配置名称）、API secret、代理状态、日志、缓存、浏览器草稿或已删除配置。"
	overrideBackupScope      = "导出包含已保存的配置、订阅元数据、自定义规则、独立全局/每配置覆写及存在的上一版 YAML；包含端口偏好（还原后下次程序启动生效）；不包含其它本地启动设置、API secret、代理状态、日志、缓存、浏览器草稿或已删除配置。"
	backupScope              = "导出包含已保存的配置、订阅元数据、自定义规则及存在的上一版 YAML；包含端口偏好（还原后下次程序启动生效）；不包含其它本地启动设置、API secret、代理状态、日志、缓存、浏览器草稿或已删除配置。"
)

var errInvalidBackup = errors.New("invalid backup")
var errBackupTooLarge = fmt.Errorf("portable backup exceeds 64 MiB: %w", errInvalidBackup)
var errBackupCommit = errors.New("backup transaction failed")

type backupUpdate struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
	Auto   bool      `json:"auto"`
}
type backupProfile struct {
	ID              string                    `json:"id"`
	Name            string                    `json:"name"`
	Source          string                    `json:"source"`
	URL             string                    `json:"url,omitempty"`
	Traffic         *subscriptionTraffic      `json:"traffic,omitempty"`
	CreatedAt       string                    `json:"createdAt"`
	UpdatedAt       string                    `json:"updatedAt"`
	Size            int64                     `json:"size"`
	Active          bool                      `json:"active"`
	LastUpdate      *backupUpdate             `json:"lastUpdate,omitempty"`
	AutoUpdateHours int                       `json:"autoUpdateHours"`
	NextUpdateAt    string                    `json:"nextUpdateAt,omitempty"`
	YAML            string                    `json:"yaml"`
	SHA256          string                    `json:"sha256"`
	PreviousYAML    string                    `json:"previousYaml,omitempty"`
	PreviousSHA256  string                    `json:"previousSha256,omitempty"`
	UpdatePolicy    *subscriptionUpdatePolicy `json:"updatePolicy,omitempty"`
	UpdateRetry     *subscriptionUpdateRetry  `json:"updateRetry,omitempty"`
	TrafficScanned  bool                      `json:"trafficScanned,omitempty"`
}
type backupDocument struct {
	SchemaVersion int             `json:"schemaVersion"`
	Version       string          `json:"version"`
	ExportedAt    string          `json:"exportedAt"`
	Scope         string          `json:"scope"`
	ActiveID      string          `json:"activeId"`
	Profiles      []backupProfile `json:"profiles"`
	Rules         []CustomRule    `json:"rules"`
	Ports         *PortSettings   `json:"ports,omitempty"`
	Overrides     *overrideStore  `json:"overrides,omitempty"`
	Checksum      string          `json:"checksum,omitempty"`
}
type backupJournalEntry struct {
	Path     string `json:"path"`
	Existed  bool   `json:"existed"`
	SHA256   string `json:"sha256,omitempty"`
	Size     int64  `json:"size,omitempty"`
	MoveFrom string `json:"moveFrom,omitempty"`
	MoveTo   string `json:"moveTo,omitempty"`
}
type backupJournal struct {
	Scoped  bool                 `json:"scoped,omitempty"`
	State   string               `json:"state"`
	Entries []backupJournalEntry `json:"entries"`
}
type backupFileChange struct {
	Path    string
	Content []byte
	Remove  bool
	MoveTo  string // Move the existing regular source to this no-clobber managed path.
}

func sha256Hex(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func (a *Application) Backup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	switch r.Method {
	case http.MethodGet:
		if err := a.begin(); err != nil {
			writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
			return
		}
		data, err := a.exportBackup()
		a.finish(backupSafeError(err))
		if err != nil {
			message := "无法生成完整配置备份"
			if errors.Is(err, errBackupTooLarge) {
				message = "完整配置备份超过 64 MiB 导出限制"
			}
			writeJSON(w, http.StatusInternalServerError, errorResponse{Error: message})
			return
		}
		filename := "mihomolite-backup-" + time.Now().UTC().Format("20060102T150405Z") + ".json"
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\""+filename+"\"")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodPost:
		if err := a.begin(); err != nil {
			writeJSON(w, http.StatusConflict, errorResponse{Error: err.Error()})
			return
		}
		a.mu.Lock()
		running := a.core != nil
		a.mu.Unlock()
		if running {
			a.finish(nil)
			writeJSON(w, http.StatusConflict, errorResponse{Error: "请先断开连接后再还原备份"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBackupJSONBytes)
		data, readErr := io.ReadAll(r.Body)
		err := readErr
		var recoverySnapshot, localRecoveryJournal string
		if err == nil {
			err = a.importBackup(data)
			if err == nil {
				recoverySnapshot = a.latestRecoverySnapshot()
				localRecoveryJournal = a.lastLocalRecoveryJournal
			}
		}
		var response ProfileResponse
		if err == nil {
			response, err = a.profileResponse()
		}
		a.finish(backupSafeError(err))
		if err != nil {
			var maxErr *http.MaxBytesError
			status, message := http.StatusBadRequest, "备份文件无效或未通过安全校验；现有配置未更改"
			if errors.As(readErr, &maxErr) {
				status, message = http.StatusRequestEntityTooLarge, "备份文件超过 64 MiB 限制"
			} else if errors.Is(err, errBackupCommit) {
				status, message = http.StatusInternalServerError, "备份还原未完成；现有数据已恢复或保留了可恢复快照"
			}
			writeJSON(w, status, errorResponse{Error: message})
			return
		}
		writeJSON(w, http.StatusOK, struct {
			ProfileResponse
			Restored             bool   `json:"restored"`
			Scope                string `json:"scope"`
			RecoverySnapshot     string `json:"recoverySnapshot"`
			LocalRecoveryJournal string `json:"localRecoveryJournal,omitempty"`
		}{ProfileResponse: response, Restored: true, Scope: backupScope, RecoverySnapshot: recoverySnapshot, LocalRecoveryJournal: localRecoveryJournal})
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, errorResponse{Error: "不支持的请求方法"})
	}
}

func backupSafeError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errBackupCommit) {
		return errors.New("配置备份事务失败，已尝试恢复原有数据")
	}
	if errors.Is(err, errBackupTooLarge) {
		return errors.New("完整配置备份超过 64 MiB 导出限制")
	}
	return errors.New("备份无效或未通过安全校验，现有配置未更改")
}

func (a *Application) exportBackup() ([]byte, error) {
	store, err := a.loadProfileStore()
	if err != nil || len(store.Profiles) > maxBackupProfiles {
		return nil, errInvalidBackup
	}
	rules, err := a.loadCustomRules()
	if err != nil || len(rules) > maxBackupRules {
		return nil, errInvalidBackup
	}
	if rules == nil {
		rules = []CustomRule{}
	}
	rb, err := json.Marshal(rules)
	if err != nil || len(rb) > maxBackupRulesBytes {
		return nil, errInvalidBackup
	}
	doc := backupDocument{SchemaVersion: 1, Version: AppVersion, ExportedAt: time.Now().UTC().Format(time.RFC3339Nano), Scope: overrideBackupScope, ActiveID: store.ActiveID, Profiles: make([]backupProfile, 0, len(store.Profiles)), Rules: rules}
	a.mu.Lock()
	ports := a.configuredPortsLocked()
	a.mu.Unlock()
	doc.Ports = &ports
	overrides, err := a.loadOverrides()
	if err != nil {
		return nil, errInvalidBackup
	}
	profileIDs := map[string]bool{}
	for _, p := range store.Profiles {
		profileIDs[p.ID] = true
	}
	// Deleted profile layers are retained locally but are not part of the live configuration backup.
	for id := range overrides.Profiles {
		if !profileIDs[id] {
			delete(overrides.Profiles, id)
		}
	}
	if overrides.Global != "" || len(overrides.Profiles) > 0 {
		doc.Overrides = &overrides
	}
	// JSON strings cannot be shorter than their raw UTF-8 YAML. Stop
	// collecting an oversized library before building a large JSON document.
	yamlBytes := 0
	for _, p := range store.Profiles {
		content, err := os.ReadFile(a.profileContentPath(p.ID))
		if err != nil || len(content) == 0 || len(content) > maxBackupYAMLBytes || !utf8.Valid(content) {
			return nil, errInvalidBackup
		}
		yamlBytes += len(content)
		if yamlBytes >= maxBackupJSONBytes {
			return nil, errBackupTooLarge
		}
		item := backupProfile{ID: p.ID, Name: p.Name, Source: p.Source, URL: p.URL, Traffic: p.Traffic, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Size: int64(len(content)), Active: p.ID == store.ActiveID, AutoUpdateHours: p.AutoUpdateHours, NextUpdateAt: p.NextUpdateAt, UpdatePolicy: p.UpdatePolicy, UpdateRetry: p.UpdateRetry, TrafficScanned: p.TrafficScanned, YAML: string(content), SHA256: sha256Hex(content)}
		if p.LastUpdate != nil {
			item.LastUpdate = &backupUpdate{At: p.LastUpdate.At, Status: p.LastUpdate.Status, Auto: p.LastUpdate.Auto}
		}
		prior, err := os.ReadFile(a.profileContentPath(p.ID) + ".bak")
		if err == nil {
			if len(prior) == 0 || len(prior) > maxBackupYAMLBytes || !utf8.Valid(prior) {
				return nil, errInvalidBackup
			}
			yamlBytes += len(prior)
			if yamlBytes >= maxBackupJSONBytes {
				return nil, errBackupTooLarge
			}
			item.PreviousYAML = string(prior)
			item.PreviousSHA256 = sha256Hex(prior)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, errInvalidBackup
		}
		doc.Profiles = append(doc.Profiles, item)
	}
	if len(doc.Profiles) > 0 && !validProfileID(doc.ActiveID) {
		return nil, errInvalidBackup
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, errInvalidBackup
	}
	if len(raw) >= maxBackupJSONBytes {
		return nil, errBackupTooLarge
	}
	doc.Checksum = sha256Hex(raw)
	output, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, errInvalidBackup
	}
	if len(output)+1 > maxBackupJSONBytes {
		return nil, errBackupTooLarge
	}
	return append(output, '\n'), nil
}

func rejectDuplicateJSONKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	var value func() error
	value = func() error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch d {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				keyToken, err := dec.Token()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok || seen[key] {
					return errInvalidBackup
				}
				seen[key] = true
				if err := value(); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim('}') {
				return errInvalidBackup
			}
		case '[':
			for dec.More() {
				if err := value(); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim(']') {
				return errInvalidBackup
			}
		default:
			return errInvalidBackup
		}
		return nil
	}
	if value() != nil {
		return errInvalidBackup
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errInvalidBackup
	}
	return nil
}

func requireJSONFields(raw json.RawMessage, required, optional []string) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return errInvalidBackup
	}
	allowed := map[string]bool{}
	for _, key := range required {
		allowed[key] = true
		if _, ok := fields[key]; !ok {
			return errInvalidBackup
		}
	}
	for _, key := range optional {
		allowed[key] = true
	}
	for key := range fields {
		if !allowed[key] {
			return errInvalidBackup
		}
	}
	return nil
}

func decodeBackupDocument(data []byte) (backupDocument, error) {
	var doc backupDocument
	if len(data) == 0 || len(data) > maxBackupJSONBytes || rejectDuplicateJSONKeys(data) != nil {
		return doc, errInvalidBackup
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return doc, errInvalidBackup
	}
	raw, _ := json.Marshal(fields)
	if requireJSONFields(raw, []string{"schemaVersion", "version", "exportedAt", "scope", "activeId", "profiles", "rules", "checksum"}, []string{"ports", "overrides"}) != nil {
		return doc, errInvalidBackup
	}
	if rawOverrides, present := fields["overrides"]; present {
		if requireJSONFields(rawOverrides, []string{"schemaVersion", "global", "profiles"}, nil) != nil {
			return doc, errInvalidBackup
		}
		var candidate overrideStore
		if json.Unmarshal(rawOverrides, &candidate) != nil {
			return doc, errInvalidBackup
		}
		if _, err := normalizeOverrideStore(&candidate); err != nil {
			return doc, errInvalidBackup
		}
	}
	if ports, present := fields["ports"]; present {
		if requireJSONFields(ports, []string{"proxy", "backend", "panel", "web"}, nil) != nil {
			return doc, errInvalidBackup
		}
		var options map[string]json.RawMessage
		_ = json.Unmarshal(ports, &options)
		for _, option := range options {
			if requireJSONFields(option, []string{"mode", "port"}, nil) != nil {
				return doc, errInvalidBackup
			}
		}
		var candidate PortSettings
		if json.Unmarshal(ports, &candidate) != nil {
			return doc, errInvalidBackup
		}
		if _, err := normalizePortSettings(candidate); err != nil {
			return doc, errInvalidBackup
		}
	}
	trimmedProfiles, trimmedRules := bytes.TrimSpace(fields["profiles"]), bytes.TrimSpace(fields["rules"])
	if len(trimmedProfiles) == 0 || trimmedProfiles[0] != '[' || len(trimmedRules) == 0 || trimmedRules[0] != '[' {
		return doc, errInvalidBackup
	}
	var ps []json.RawMessage
	if json.Unmarshal(fields["profiles"], &ps) != nil || len(ps) > maxBackupProfiles {
		return doc, errInvalidBackup
	}
	for _, raw := range ps {
		if requireJSONFields(raw, []string{"id", "name", "source", "createdAt", "updatedAt", "size", "active", "autoUpdateHours", "yaml", "sha256"}, []string{"url", "traffic", "lastUpdate", "nextUpdateAt", "previousYaml", "previousSha256", "updatePolicy", "updateRetry", "trafficScanned"}) != nil {
			return doc, errInvalidBackup
		}
		var f map[string]json.RawMessage
		_ = json.Unmarshal(raw, &f)
		if traffic, ok := f["traffic"]; ok && string(traffic) != "null" && requireJSONFields(traffic, []string{"checkedAt"}, []string{"upload", "download", "total", "expire", "remaining", "used", "source", "expireDate"}) != nil {
			return doc, errInvalidBackup
		}
		if p, ok := f["updatePolicy"]; ok && requireJSONFields(p, []string{"mode", "conditional", "failureBackoff"}, []string{"userAgent"}) != nil {
			return doc, errInvalidBackup
		}
		if retry, ok := f["updateRetry"]; ok && requireJSONFields(retry, []string{"consecutiveFailures", "lastFailureAt", "retryAt"}, nil) != nil {
			return doc, errInvalidBackup
		}
		if u, ok := f["lastUpdate"]; ok && string(u) != "null" && requireJSONFields(u, []string{"at", "status", "auto"}, nil) != nil {
			return doc, errInvalidBackup
		}
	}
	var rs []json.RawMessage
	if json.Unmarshal(fields["rules"], &rs) != nil || len(rs) > maxBackupRules {
		return doc, errInvalidBackup
	}
	for _, raw := range rs {
		if requireJSONFields(raw, []string{"id", "type", "value", "policy", "enabled"}, []string{"note", "noResolve"}) != nil {
			return doc, errInvalidBackup
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&doc) != nil {
		return doc, errInvalidBackup
	}
	var extra any
	if !errors.Is(dec.Decode(&extra), io.EOF) {
		return doc, errInvalidBackup
	}
	if doc.SchemaVersion != 1 || doc.Version == "" || (doc.Scope != overrideBackupScope && doc.Scope != backupScope && (doc.Scope != legacyBackupScope || doc.Ports != nil)) || len(doc.Profiles) > maxBackupProfiles || len(doc.Rules) > maxBackupRules {
		return doc, errInvalidBackup
	}
	if _, err := time.Parse(time.RFC3339Nano, doc.ExportedAt); err != nil {
		return doc, errInvalidBackup
	}
	checksum := doc.Checksum
	if len(checksum) != 64 || strings.ToLower(checksum) != checksum {
		return doc, errInvalidBackup
	}
	want, err := hex.DecodeString(checksum)
	if err != nil {
		return doc, errInvalidBackup
	}
	doc.Checksum = ""
	canonical, err := json.Marshal(doc)
	if err != nil {
		return doc, errInvalidBackup
	}
	actual := sha256.Sum256(canonical)
	if subtle.ConstantTimeCompare(want, actual[:]) != 1 {
		return doc, errInvalidBackup
	}
	doc.Checksum = checksum
	return doc, nil
}

func validateBackupRules(rules []CustomRule) ([]CustomRule, error) {
	if len(rules) > maxBackupRules {
		return nil, errInvalidBackup
	}
	clean := append([]CustomRule(nil), rules...)
	ids, dups := map[string]bool{}, map[string]bool{}
	for i := range clean {
		original := clean[i]
		if original.ID == "" || len(original.ID) > 100 || strings.ContainsAny(original.ID, "/\\\r\n\x00") || ids[original.ID] {
			return nil, errInvalidBackup
		}
		ids[original.ID] = true
		if validateCustomRule(&clean[i]) != nil || clean[i] != original {
			return nil, errInvalidBackup
		}
		key := original.Type + "\x00" + original.Value + "\x00" + original.Policy
		if dups[key] {
			return nil, errInvalidBackup
		}
		dups[key] = true
	}
	raw, err := json.Marshal(clean)
	if err != nil || len(raw) > maxBackupRulesBytes {
		return nil, errInvalidBackup
	}
	return clean, nil
}

func validateBackupProfile(p backupProfile, active string) (Profile, []byte, []byte, error) {
	var out Profile
	if !validProfileID(p.ID) || strings.ToLower(p.ID) != p.ID || p.Active != (p.ID == active) || p.Size < 1 || p.Size > maxBackupYAMLBytes || int64(len(p.YAML)) != p.Size || !utf8.ValidString(p.YAML) || sha256Hex([]byte(p.YAML)) != p.SHA256 {
		return out, nil, nil, errInvalidBackup
	}
	name, err := normalizeProfileName(p.Name)
	if err != nil || name != p.Name {
		return out, nil, nil, errInvalidBackup
	}
	if _, err := time.Parse(time.RFC3339, p.CreatedAt); err != nil {
		return out, nil, nil, errInvalidBackup
	}
	if _, err := time.Parse(time.RFC3339, p.UpdatedAt); err != nil {
		return out, nil, nil, errInvalidBackup
	}
	if p.Source != "local" && p.Source != "subscription" {
		return out, nil, nil, errInvalidBackup
	}
	if !validSubscriptionTraffic(p.Traffic) {
		return out, nil, nil, errInvalidBackup
	}
	if p.Source == "local" {
		if p.URL != "" || p.Traffic != nil || p.TrafficScanned || p.AutoUpdateHours != 0 || p.NextUpdateAt != "" {
			return out, nil, nil, errInvalidBackup
		}
	} else {
		address, err := normalizeSubscriptionURL(p.URL)
		if err != nil || address != p.URL {
			return out, nil, nil, errInvalidBackup
		}
		if !validSubscriptionAutoHours(p.AutoUpdateHours) {
			return out, nil, nil, errInvalidBackup
		}
		if p.AutoUpdateHours == 0 && p.NextUpdateAt != "" {
			return out, nil, nil, errInvalidBackup
		}
		if p.AutoUpdateHours > 0 {
			if _, err := time.Parse(time.RFC3339Nano, p.NextUpdateAt); err != nil {
				return out, nil, nil, errInvalidBackup
			}
		}
	}
	var last *subscriptionUpdate
	if p.LastUpdate != nil {
		if p.Source != "subscription" || p.LastUpdate.At.IsZero() || (p.LastUpdate.Status != "success" && p.LastUpdate.Status != "unchanged" && p.LastUpdate.Status != "failed" && p.LastUpdate.Status != "saved") {
			return out, nil, nil, errInvalidBackup
		}
		last = &subscriptionUpdate{At: p.LastUpdate.At, Status: p.LastUpdate.Status, Auto: p.LastUpdate.Auto}
	}
	var previous []byte
	if p.PreviousYAML == "" {
		if p.PreviousSHA256 != "" {
			return out, nil, nil, errInvalidBackup
		}
	} else {
		if len(p.PreviousYAML) > maxBackupYAMLBytes || !utf8.ValidString(p.PreviousYAML) || p.PreviousSHA256 == "" || sha256Hex([]byte(p.PreviousYAML)) != p.PreviousSHA256 {
			return out, nil, nil, errInvalidBackup
		}
		previous = []byte(p.PreviousYAML)
	}
	out = Profile{ID: p.ID, Name: p.Name, Source: p.Source, URL: p.URL, Traffic: p.Traffic, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, Size: p.Size, Active: p.Active, LastUpdate: last, AutoUpdateHours: p.AutoUpdateHours, NextUpdateAt: p.NextUpdateAt, UpdatePolicy: p.UpdatePolicy, UpdateRetry: p.UpdateRetry, TrafficScanned: p.TrafficScanned}
	if !validSubscriptionProfileMetadata(out) {
		return Profile{}, nil, nil, errInvalidBackup
	}
	return out, []byte(p.YAML), previous, nil
}

func checkBackupResourcePaths(content []byte) error {
	var doc yaml.Node
	if yaml.Unmarshal(content, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return errInvalidBackup
	}
	root, err := materializeConfigRoot(doc.Content[0])
	if err != nil {
		return errInvalidBackup
	}
	for _, section := range []string{"proxy-providers", "rule-providers"} {
		providers := mappingValue(root, section)
		if providers == nil {
			continue
		}
		if providers.Kind != yaml.MappingNode {
			return errInvalidBackup
		}
		for index := 1; index < len(providers.Content); index += 2 {
			provider := providers.Content[index]
			if provider.Kind != yaml.MappingNode {
				return errInvalidBackup
			}
			if field := mappingValue(provider, "path"); field != nil {
				if field.Kind != yaml.ScalarNode {
					return errInvalidBackup
				}
				if _, err := validateProviderResourcePath(field.Value); err != nil {
					return errInvalidBackup
				}
			}
			if field := mappingValue(provider, "url"); field != nil {
				address, err := url.Parse(field.Value)
				if field.Kind != yaml.ScalarNode || err != nil || address.User != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" {
					return errInvalidBackup
				}
			}
		}
	}
	return nil
}

func (a *Application) validateBackupYAML(content []byte, rules []CustomRule) error {
	empty := emptyOverrideStore()
	return a.validateBackupYAMLWithOverrides(content, "", rules, &empty)
}

func (a *Application) validateBackupYAMLWithOverrides(content []byte, id string, rules []CustomRule, overrides *overrideStore) error {
	if len(content) == 0 || len(content) > maxBackupYAMLBytes || !utf8.Valid(content) || checkBackupResourcePaths(content) != nil {
		return errInvalidBackup
	}
	var doc yaml.Node
	if yaml.Unmarshal(content, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return errInvalidBackup
	}
	root, err := materializeConfigRoot(doc.Content[0])
	if err != nil || (mappingValue(root, "proxies") == nil && mappingValue(root, "proxy-providers") == nil) {
		return errInvalidBackup
	}
	_, rendered, err := a.prepareProfileConfig(content, id, RuntimeConfig{}, rules, overrides)
	if err != nil || a.testConfigOfflineContext(context.Background(), rendered) != nil {
		return errInvalidBackup
	}
	return nil
}

func (a *Application) importBackup(data []byte) error {
	doc, err := decodeBackupDocument(data)
	if err != nil {
		return errInvalidBackup
	}
	rules, err := validateBackupRules(doc.Rules)
	if err != nil {
		return errInvalidBackup
	}
	overrides, err := normalizeOverrideStore(doc.Overrides)
	if err != nil {
		return errInvalidBackup
	}
	for id := range overrides.Profiles {
		found := false
		for _, item := range doc.Profiles {
			if item.ID == id {
				found = true
				break
			}
		}
		if !found {
			return errInvalidBackup
		}
	}
	seen := map[string]bool{}
	profiles := make([]Profile, 0, len(doc.Profiles))
	contents, previous := map[string][]byte{}, map[string][]byte{}
	var total int64
	for _, item := range doc.Profiles {
		if seen[item.ID] {
			return errInvalidBackup
		}
		seen[item.ID] = true
		p, content, prior, err := validateBackupProfile(item, doc.ActiveID)
		if err != nil {
			return errInvalidBackup
		}
		total += int64(len(content) + len(prior))
		if total > maxBackupJSONBytes {
			return errInvalidBackup
		}
		candidateRules := []CustomRule{}
		if p.ID == doc.ActiveID {
			candidateRules = rules
		}
		if a.validateBackupYAMLWithOverrides(content, p.ID, candidateRules, &overrides) != nil {
			return errInvalidBackup
		}
		if len(prior) > 0 && a.validateBackupYAMLWithOverrides(prior, p.ID, []CustomRule{}, &overrides) != nil {
			return errInvalidBackup
		}
		profiles = append(profiles, p)
		contents[p.ID] = content
		if len(prior) > 0 {
			previous[p.ID] = prior
		}
	}
	if len(profiles) == 0 {
		if doc.ActiveID != "" {
			return errInvalidBackup
		}
		if overrides.Global != "" {
			if a.validateBackupYAMLWithOverrides([]byte(defaultConfig), "", []CustomRule{}, &overrides) != nil {
				return errInvalidBackup
			}
		}
	} else if !seen[doc.ActiveID] {
		return errInvalidBackup
	}
	clean, err := validateBackupRules(rules)
	if err != nil {
		return errInvalidBackup
	}
	store := profileStore{ActiveID: doc.ActiveID, Profiles: profiles}
	for i := range store.Profiles {
		store.Profiles[i].Active = store.Profiles[i].ID == store.ActiveID
		store.Profiles[i].Pending = false
		store.Profiles[i].HasUpdateDiff = false
	}
	storeBytes, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return errInvalidBackup
	}
	storeBytes = append(storeBytes, '\n')
	ruleBytes, err := json.MarshalIndent(clean, "", "  ")
	if err != nil || len(ruleBytes) > maxBackupRulesBytes {
		return errInvalidBackup
	}
	ruleBytes = append(ruleBytes, '\n')
	overrideBytes, err := json.MarshalIndent(overrides, "", "  ")
	if err != nil || len(overrideBytes)+1 > maxOverrideStoreBytes {
		return errInvalidBackup
	}
	overrideBytes = append(overrideBytes, '\n')
	changes := map[string]backupFileChange{}
	managed, err := managedProfilePaths(a.dataDir)
	if err != nil {
		return errInvalidBackup
	}
	for _, path := range managed {
		changes[path] = backupFileChange{Path: path, Remove: true}
	}
	for _, p := range profiles {
		rel := filepath.ToSlash(filepath.Join("profiles", p.ID+".yaml"))
		changes[rel] = backupFileChange{Path: rel, Content: contents[p.ID]}
		bak := rel + ".bak"
		if prior, ok := previous[p.ID]; ok {
			changes[bak] = backupFileChange{Path: bak, Content: prior}
		} else {
			changes[bak] = backupFileChange{Path: bak, Remove: true}
		}
		diff := filepath.ToSlash(filepath.Join("profiles", p.ID+".subscription-diff.json"))
		changes[diff] = backupFileChange{Path: diff, Remove: true}
	}
	ordered := make([]backupFileChange, 0, len(changes)+6)
	for _, c := range changes {
		ordered = append(ordered, c)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	ordered = append(ordered, backupFileChange{Path: "profiles.json", Content: storeBytes}, backupFileChange{Path: "custom-rules.json", Content: ruleBytes}, backupFileChange{Path: "overrides.json", Content: overrideBytes}, backupFileChange{Path: "pending-profile", Remove: true})
	if doc.ActiveID == "" {
		ordered = append(ordered, backupFileChange{Path: "source.yaml", Remove: true})
	} else {
		ordered = append(ordered, backupFileChange{Path: "source.yaml", Content: contents[doc.ActiveID]})
	}
	name := ""
	for _, p := range profiles {
		if p.ID == doc.ActiveID {
			name = p.Name
			break
		}
	}
	settings, err := a.settingsWithProfileName(name)
	if err != nil {
		return errInvalidBackup
	}
	var pendingSettings Settings
	if json.Unmarshal(settings, &pendingSettings) != nil {
		return errInvalidBackup
	}
	if doc.Ports != nil {
		pendingSettings.Ports, err = normalizePortSettings(*doc.Ports)
		if err != nil {
			return errInvalidBackup
		}
		settings, err = json.MarshalIndent(pendingSettings, "", "  ")
		if err != nil {
			return errInvalidBackup
		}
	}
	ordered = append(ordered, backupFileChange{Path: "@launcher.json", Content: settings})
	if err := a.commitBackupFiles(ordered); err != nil {
		return errBackupCommit
	}
	a.mu.Lock()
	if a.config != nil {
		a.activePortsLocked()
		a.config.ConfigName = name
		if doc.Ports != nil {
			a.config.Ports = pendingSettings.Ports
		}
	}
	a.mu.Unlock()
	a.profileRevision.Add(1)
	return nil
}

func (a *Application) settingsWithProfileName(name string) ([]byte, error) {
	settings := Settings{Listen: "127.0.0.1:17653"}
	path := filepath.Join(a.baseDir, "launcher.json")
	raw, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(raw, &settings) != nil {
			return nil, errInvalidBackup
		}
		var rawMap map[string]json.RawMessage
		if json.Unmarshal(raw, &rawMap) == nil && rawMap != nil {
			encodedName, marshalErr := json.Marshal(name)
			if marshalErr != nil {
				return nil, marshalErr
			}
			rawMap["configName"] = encodedName
			encoded, marshalErr := json.MarshalIndent(rawMap, "", "  ")
			if marshalErr != nil {
				return nil, marshalErr
			}
			return append(encoded, '\n'), nil
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if a.config != nil {
			settings = *a.config
		}
	} else {
		return nil, err
	}
	settings.ConfigName = name
	encoded, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

func managedProfilePaths(dataDir string) ([]string, error) {
	dir := filepath.Join(dataDir, "profiles")
	if err := checkBackupPath(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		for _, suffix := range []string{".yaml", ".yaml.bak", ".subscription-diff.json"} {
			id := strings.TrimSuffix(name, suffix)
			if id != name && validProfileID(id) {
				rel := "profiles/" + name
				if err := ensureBackupTarget(dataDir, rel); err != nil {
					return nil, err
				}
				paths = append(paths, rel)
				break
			}
		}
	}
	return paths, nil
}
func validBackupRelativePath(path string) bool {
	if filepath.IsAbs(path) || strings.Contains(path, "..") || strings.Contains(path, "\\") {
		return false
	}
	switch path {
	case "@launcher.json", "profiles.json", "source.yaml", "custom-rules.json", "overrides.json", "pending-profile":
		return true
	}
	if !strings.HasPrefix(path, "profiles/") {
		return false
	}
	name := strings.TrimPrefix(path, "profiles/")
	for _, suffix := range []string{".yaml", ".yaml.bak", ".subscription-diff.json", ".yaml.deleted"} {
		id := strings.TrimSuffix(name, suffix)
		if id != name && validProfileID(id) {
			return true
		}
	}
	// New archive names end with a fixed-width hex token. Keep accepting
	// the legacy suffix above so startup can replay old prepared journals.
	id, token, ok := strings.Cut(name, ".yaml.deleted-")
	if !ok || !validProfileID(id) || len(token) != 2*profileArchiveTokenBytes {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}

func validBackupMove(source, destination string) bool {
	if !validBackupRelativePath(source) || !validBackupRelativePath(destination) {
		return false
	}
	if !strings.HasPrefix(source, "profiles/") || !strings.HasPrefix(destination, "profiles/") {
		return false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(source, "profiles/"), ".yaml")
	return validProfileID(id) && source == "profiles/"+id+".yaml" &&
		(destination == source+".deleted" || strings.HasPrefix(destination, source+".deleted-"))
}
func backupTarget(dataDir, rel string) string {
	if rel == "@launcher.json" {
		return filepath.Join(filepath.Dir(dataDir), "launcher.json")
	}
	return filepath.Join(dataDir, filepath.FromSlash(rel))
}

var backupReplaceFile = replaceFile
var backupMoveNoReplace = componentRenameNoReplace

type managedCommitMode uint8

const (
	managedWithPortableSnapshot managedCommitMode = iota
	managedScopedSubscription
	managedReusableProfileJournal
)

const profileTransactionSlotName = "snapshot-profile-transaction"

func (a *Application) commitBackupFiles(changes []backupFileChange) error {
	return a.commitManagedFiles(changes, managedWithPortableSnapshot)
}

// Profile mutations reuse a checked changed-file journal. Full portable
// snapshots remain reserved for explicit backup restore operations.
func (a *Application) commitProfileFiles(changes []backupFileChange) error {
	return a.commitManagedFiles(changes, managedReusableProfileJournal)
}

func (a *Application) commitLocalProfileFiles(changes []backupFileChange) error {
	return a.commitProfileFiles(changes)
}

// Scheduled content updates keep a scoped recovery journal, not a full export
// of every subscription. The same checked targets and startup recovery apply.
func (a *Application) commitSubscriptionFiles(changes []backupFileChange) error {
	return a.commitManagedFiles(changes, managedScopedSubscription)
}

func scopedSubscriptionPath(path, id string) bool {
	switch path {
	case "profiles.json", "source.yaml", "pending-profile", "profiles/" + id + ".yaml", "profiles/" + id + ".yaml.bak", "profiles/" + id + ".subscription-diff.json":
		return true
	}
	return false
}

func scopedSubscriptionID(changes []backupFileChange) (string, error) {
	id := ""
	for _, change := range changes {
		if strings.HasPrefix(change.Path, "profiles/") && strings.HasSuffix(change.Path, ".yaml") {
			candidate := strings.TrimSuffix(strings.TrimPrefix(change.Path, "profiles/"), ".yaml")
			if !validProfileID(candidate) || id != "" {
				return "", errInvalidBackup
			}
			id = candidate
		}
	}
	if id == "" {
		return "", errInvalidBackup
	}
	for _, change := range changes {
		if change.MoveTo != "" || !scopedSubscriptionPath(change.Path, id) {
			return "", errInvalidBackup
		}
	}
	return id, nil
}

func validateProfileJournalImages(root string, journal *backupJournal) error {
	allowed := make(map[string]backupJournalEntry)
	if journal != nil {
		for _, entry := range journal.Entries {
			if entry.Existed {
				allowed[entry.Path] = entry
			}
		}
	}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errInvalidBackup
		}
		if path == root {
			if !info.IsDir() {
				return errInvalidBackup
			}
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return errInvalidBackup
		}
		relative = filepath.ToSlash(relative)
		if info.IsDir() {
			if relative != "profiles" {
				return errInvalidBackup
			}
			return nil
		}
		if !info.Mode().IsRegular() || !validBackupRelativePath(relative) {
			return errInvalidBackup
		}
		if journal != nil {
			entry, ok := allowed[relative]
			if !ok || info.Size() != entry.Size {
				return errInvalidBackup
			}
			raw, err := os.ReadFile(path)
			if err != nil || sha256Hex(raw) != entry.SHA256 {
				return errInvalidBackup
			}
			delete(allowed, relative)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if journal != nil && len(allowed) != 0 {
		return errInvalidBackup
	}
	return nil
}

func isAtomicTempName(name string) bool {
	return strings.HasPrefix(name, ".tmp-") && len(name) > len(".tmp-")
}

func cleanSlotTempFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !isAtomicTempName(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if checkBackupPath(path) != nil {
			return errInvalidBackup
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errInvalidBackup
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func prepareProfileJournalSlot(root string) (string, error) {
	snapshot := filepath.Join(root, profileTransactionSlotName)
	if err := checkBackupPath(snapshot); err != nil {
		return "", errInvalidBackup
	}
	info, err := os.Lstat(snapshot)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(snapshot, 0o700); err != nil {
			return "", err
		}
		marker := filepath.Join(snapshot, "profile-transaction.slot")
		if err := atomicWrite(marker, []byte("mihomo-profile-transaction-v1\n"), 0o600); err != nil {
			_ = os.Remove(snapshot)
			return "", err
		}
		return snapshot, nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errInvalidBackup
	}
	// Never clean temp files if an active prepared journal exists.
	journalPath := filepath.Join(snapshot, "journal.json")
	if checkBackupPath(journalPath) != nil {
		return "", errInvalidBackup
	}
	journalFound := false
	if jInfo, jErr := os.Lstat(journalPath); jErr == nil {
		if !jInfo.Mode().IsRegular() || jInfo.Mode()&os.ModeSymlink != 0 {
			return "", errInvalidBackup
		}
		raw, err := os.ReadFile(journalPath)
		if err != nil {
			return "", err
		}
		journal, err := decodeManagedJournal(raw, snapshot)
		if err != nil || journal.Scoped {
			return "", errInvalidBackup
		}
		if journal.State == "prepared" {
			return "", errBackupCommit
		}
		if journal.State != "committed" && journal.State != "rolled-back" {
			return "", errInvalidBackup
		}
		journalFound = true
	} else if !errors.Is(jErr, os.ErrNotExist) {
		return "", jErr
	}
	// No active prepared transaction: safely remove crashed atomicWrite .tmp-* leftovers.
	if err := cleanSlotTempFiles(snapshot); err != nil {
		return "", err
	}
	if err := cleanSlotTempFiles(filepath.Join(snapshot, "files")); err != nil {
		return "", err
	}
	if err := cleanSlotTempFiles(filepath.Join(snapshot, "files", "profiles")); err != nil {
		return "", err
	}
	marker := filepath.Join(snapshot, "profile-transaction.slot")
	if checkBackupPath(marker) != nil {
		return "", errInvalidBackup
	}
	markerInfo, err := os.Lstat(marker)
	if errors.Is(err, os.ErrNotExist) {
		// A crash between mkdir and the initial marker write leaves a harmless
		// empty directory (after cleaning crashed .tmp-* files). Repair only
		// that exact state; never adopt or erase an unmarked slot with other files.
		entries, readErr := os.ReadDir(snapshot)
		if readErr != nil || len(entries) != 0 {
			return "", errInvalidBackup
		}
		if err := atomicWrite(marker, []byte("mihomo-profile-transaction-v1\n"), 0o600); err != nil {
			return "", err
		}
		markerInfo, err = os.Lstat(marker)
	}
	if err != nil || !markerInfo.Mode().IsRegular() {
		return "", errInvalidBackup
	}
	markerBytes, err := os.ReadFile(marker)
	if err != nil || string(markerBytes) != "mihomo-profile-transaction-v1\n" {
		return "", errInvalidBackup
	}
	entries, err := os.ReadDir(snapshot)
	if err != nil {
		return "", err
	}
	filesFound := false
	for _, entry := range entries {
		path := filepath.Join(snapshot, entry.Name())
		if checkBackupPath(path) != nil {
			return "", errInvalidBackup
		}
		switch entry.Name() {
		case "profile-transaction.slot":
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				return "", errInvalidBackup
			}
		case "journal.json":
			if !journalFound {
				return "", errInvalidBackup
			}
		case "files":
			if !entry.IsDir() {
				return "", errInvalidBackup
			}
			filesFound = true
		default:
			return "", errInvalidBackup
		}
	}
	if filesFound {
		files := filepath.Join(snapshot, "files")
		if checkBackupPath(files) != nil || validateProfileJournalImages(files, nil) != nil {
			return "", errInvalidBackup
		}
	}
	return snapshot, nil
}

func clearProfileJournalImages(snapshot string) error {
	files := filepath.Join(snapshot, "files")
	if checkBackupPath(files) != nil {
		return errInvalidBackup
	}
	info, err := os.Lstat(files)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || validateProfileJournalImages(files, nil) != nil {
		return errInvalidBackup
	}
	return os.RemoveAll(files)
}

func decodeManagedJournal(raw []byte, directory string) (backupJournal, error) {
	var journal backupJournal
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if len(raw) > 1<<20 || decoder.Decode(&journal) != nil || decoder.Decode(new(any)) != io.EOF || len(journal.Entries) > maxBackupJournalEntries {
		return journal, errInvalidBackup
	}
	if len(journal.Entries) == 0 && !(journal.Scoped && journal.State == "staging") {
		return journal, errInvalidBackup
	}
	seen := map[string]backupJournalEntry{}
	scopedID := ""
	if journal.Scoped {
		scopedID = strings.TrimPrefix(filepath.Base(directory), "snapshot-subscription-")
		if !validProfileID(scopedID) || filepath.Base(directory) != "snapshot-subscription-"+scopedID {
			return journal, errInvalidBackup
		}
	}
	for _, entry := range journal.Entries {
		if !validBackupRelativePath(entry.Path) || seen[entry.Path].Path != "" {
			return journal, errInvalidBackup
		}
		if journal.Scoped && !scopedSubscriptionPath(entry.Path, scopedID) {
			return journal, errInvalidBackup
		}
		if entry.MoveTo != "" && !validBackupMove(entry.Path, entry.MoveTo) {
			return journal, errInvalidBackup
		}
		if entry.MoveFrom != "" && !validBackupMove(entry.MoveFrom, entry.Path) {
			return journal, errInvalidBackup
		}
		seen[entry.Path] = entry
	}
	for _, entry := range journal.Entries {
		if entry.MoveTo != "" {
			destination, ok := seen[entry.MoveTo]
			if !ok || destination.MoveFrom != entry.Path || !entry.Existed || destination.Existed || entry.Size != destination.Size || entry.SHA256 != destination.SHA256 {
				return journal, errInvalidBackup
			}
		}
		if entry.MoveFrom != "" {
			source, ok := seen[entry.MoveFrom]
			if !ok || source.MoveTo != entry.Path || !source.Existed || entry.Existed || source.Size != entry.Size || source.SHA256 != entry.SHA256 {
				return journal, errInvalidBackup
			}
		}
	}
	switch journal.State {
	case "prepared", "committed", "rolled-back":
	case "staging":
		if !journal.Scoped {
			return journal, errInvalidBackup
		}
	default:
		return journal, errInvalidBackup
	}
	return journal, nil
}

func (a *Application) commitManagedFiles(changes []backupFileChange, mode managedCommitMode) error {
	portableSnapshot := mode == managedWithPortableSnapshot
	scoped := mode == managedScopedSubscription
	reusableProfileJournal := mode == managedReusableProfileJournal
	if mode > managedReusableProfileJournal {
		return errInvalidBackup
	}
	if len(changes) == 0 {
		return nil
	}
	journalEntryCount := len(changes)
	for _, change := range changes {
		if change.MoveTo != "" {
			journalEntryCount++
		}
	}
	if journalEntryCount > maxBackupJournalEntries {
		return errInvalidBackup
	}
	a.backupFiles.Lock()
	defer a.backupFiles.Unlock()
	if err := checkBackupPath(a.dataDir); err != nil {
		return err
	}
	seen := map[string]bool{}
	moves := map[string]string{} // destination -> source
	for _, change := range changes {
		if seen[change.Path] || ensureBackupTarget(a.dataDir, change.Path) != nil || (change.Remove && change.MoveTo != "") {
			return errInvalidBackup
		}
		seen[change.Path] = true
		if change.MoveTo != "" {
			if change.Remove || len(change.Content) != 0 || !validBackupMove(change.Path, change.MoveTo) || seen[change.MoveTo] || ensureBackupTarget(a.dataDir, change.MoveTo) != nil {
				return errInvalidBackup
			}
			if _, exists := moves[change.Path]; exists {
				return errInvalidBackup
			}
			moves[change.MoveTo] = change.Path
		}
	}
	for destination, source := range moves {
		if seen[destination] || ensureBackupTarget(a.dataDir, source) != nil {
			return errInvalidBackup
		}
		if _, err := os.Lstat(backupTarget(a.dataDir, source)); err != nil {
			return errInvalidBackup
		}
		if _, err := os.Lstat(backupTarget(a.dataDir, destination)); err == nil || !errors.Is(err, os.ErrNotExist) {
			return errInvalidBackup
		}
	}
	// The changed-file journal below is required for every transaction.
	// Retain a separate importable snapshot for manual operations only when
	// it fits the portable format. Its aggregate size cap is not a local
	// transaction limit; other export errors still fail closed.
	var before []byte
	if portableSnapshot {
		var err error
		before, err = a.exportBackup()
		if err != nil && !errors.Is(err, errBackupTooLarge) {
			return err
		}
	}
	stage, err := os.MkdirTemp(a.dataDir, ".backup-import-staging-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	for _, change := range changes {
		if !change.Remove && change.MoveTo == "" {
			if err := atomicWrite(filepath.Join(stage, filepath.FromSlash(change.Path)), change.Content, 0o600); err != nil {
				return err
			}
		}
	}
	root := filepath.Join(a.dataDir, "backup-import-recovery")
	if err := checkBackupPath(root); err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	var snapshot string
	if reusableProfileJournal {
		snapshot, err = prepareProfileJournalSlot(root)
		if errors.Is(err, errBackupCommit) {
			a.mu.Lock()
			a.backupRecoveryBlocked = true
			a.mu.Unlock()
		}
		if err != nil {
			return err
		}
		if err := clearProfileJournalImages(snapshot); err != nil {
			return err
		}
	} else if !scoped {
		snapshot, err = os.MkdirTemp(root, "snapshot-"+time.Now().UTC().Format("20060102T150405.000000000Z")+"-")
		if err != nil {
			return err
		}
	} else {
		id, idErr := scopedSubscriptionID(changes)
		if idErr != nil {
			return idErr
		}
		snapshot = filepath.Join(root, "snapshot-subscription-"+id)
		if checkBackupPath(snapshot) != nil {
			return errInvalidBackup
		}
		journalPath := filepath.Join(snapshot, "journal.json")
		if checkBackupPath(journalPath) != nil {
			return errInvalidBackup
		}
		previous, readErr := os.ReadFile(journalPath)
		if readErr == nil {
			old, decodeErr := decodeManagedJournal(previous, snapshot)
			if decodeErr != nil || !old.Scoped {
				return errInvalidBackup
			}
			if old.State == "prepared" {
				a.mu.Lock()
				a.backupRecoveryBlocked = true
				a.mu.Unlock()
				return errBackupCommit
			}
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		if err := os.MkdirAll(snapshot, 0o700); err != nil {
			return err
		}
		// Retire only a finished scoped transaction before reusing its fixed files.
		// Staging cannot have changed targets; a crash here must not replay old images.
		if err := writeBackupJournal(snapshot, backupJournal{Scoped: true, State: "staging", Entries: []backupJournalEntry{}}); err != nil {
			return err
		}
	}
	if before != nil {
		if err := atomicWrite(filepath.Join(snapshot, "backup.json"), before, 0o600); err != nil {
			return err
		}
	}
	journal := backupJournal{Scoped: scoped, State: "prepared", Entries: make([]backupJournalEntry, 0, len(changes))}
	for _, change := range changes {
		target := backupTarget(a.dataDir, change.Path)
		entry := backupJournalEntry{Path: change.Path}
		info, readErr := os.Lstat(target)
		if change.MoveTo != "" {
			if readErr != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
				return errInvalidBackup
			}
			raw, readErr := os.ReadFile(target)
			if readErr != nil {
				return readErr
			}
			if err := atomicWrite(filepath.Join(snapshot, "files", filepath.FromSlash(change.Path)), raw, 0o600); err != nil {
				return err
			}
			entry.Existed = true
			entry.SHA256, entry.Size = sha256Hex(raw), int64(len(raw))
			entry.MoveTo = change.MoveTo
			destination := backupJournalEntry{Path: change.MoveTo, MoveFrom: change.Path, Size: entry.Size, SHA256: entry.SHA256}
			journal.Entries = append(journal.Entries, entry, destination)
			continue
		}
		if readErr == nil {
			if !info.Mode().IsRegular() || info.Size() > 16<<20 {
				return errInvalidBackup
			}
			raw, readErr := os.ReadFile(target)
			if readErr != nil {
				return readErr
			}
			if err := atomicWrite(filepath.Join(snapshot, "files", filepath.FromSlash(change.Path)), raw, 0o600); err != nil {
				return err
			}
			entry.Existed = true
			entry.SHA256 = sha256Hex(raw)
			entry.Size = int64(len(raw))
		} else if !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		journal.Entries = append(journal.Entries, entry)
	}
	if err := writeBackupJournal(snapshot, journal); err != nil {
		return err
	}
	rollback := func() error {
		restoreErr := restoreBackupJournal(a.dataDir, snapshot, journal)
		if restoreErr == nil {
			journal.State = "rolled-back"
			restoreErr = writeBackupJournal(snapshot, journal)
		}
		if restoreErr != nil {
			a.mu.Lock()
			a.backupRecoveryBlocked = true
			a.mu.Unlock()
		}
		return errBackupCommit
	}
	for _, change := range changes {
		if err := ensureBackupTarget(a.dataDir, change.Path); err != nil {
			return rollback()
		}
		target := backupTarget(a.dataDir, change.Path)
		if change.MoveTo != "" {
			if err := ensureBackupTarget(a.dataDir, change.MoveTo); err != nil {
				return rollback()
			}
			err = backupMoveNoReplace(target, backupTarget(a.dataDir, change.MoveTo))
		} else if change.Remove {
			err = os.Remove(target)
			if errors.Is(err, os.ErrNotExist) {
				err = nil
			}
		} else {
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return rollback()
			}
			err = backupReplaceFile(filepath.Join(stage, filepath.FromSlash(change.Path)), target)
		}
		if err != nil {
			return rollback()
		}
	}
	journal.State = "committed"
	if err := writeBackupJournal(snapshot, journal); err != nil {
		return rollback()
	}
	if portableSnapshot {
		relative := filepath.Join("data", "backup-import-recovery", filepath.Base(snapshot))
		a.lastBackupSnapshot, a.lastLocalRecoveryJournal = "", ""
		if before != nil {
			a.lastBackupSnapshot = filepath.ToSlash(filepath.Join(relative, "backup.json"))
		} else {
			a.lastLocalRecoveryJournal = filepath.ToSlash(filepath.Join(relative, "journal.json"))
		}
	}
	return nil
}
func (a *Application) latestRecoverySnapshot() string { return a.lastBackupSnapshot }
func ensureBackupTarget(dataDir, rel string) error {
	if !validBackupRelativePath(rel) {
		return errInvalidBackup
	}
	target := backupTarget(dataDir, rel)
	if err := checkBackupPath(target); err != nil {
		return err
	}
	if info, err := os.Lstat(target); err == nil && !info.Mode().IsRegular() {
		return errInvalidBackup
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
func writeBackupJournal(dir string, journal backupJournal) error {
	if err := checkBackupPath(filepath.Join(dir, "journal.json")); err != nil {
		return err
	}
	raw, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, "journal.json"), raw, 0o600)
}
func readBackupJournalImage(snapshot string, entry backupJournalEntry) ([]byte, error) {
	source := filepath.Join(snapshot, "files", filepath.FromSlash(entry.Path))
	if checkBackupPath(source) != nil {
		return nil, errInvalidBackup
	}
	info, err := os.Lstat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() != entry.Size || entry.Size > 16<<20 {
		return nil, errInvalidBackup
	}
	raw, err := os.ReadFile(source)
	if err != nil || int64(len(raw)) != entry.Size || sha256Hex(raw) != entry.SHA256 {
		return nil, errInvalidBackup
	}
	return raw, nil
}

func restoreBackupJournal(dataDir, snapshot string, journal backupJournal) error {
	if len(journal.Entries) == 0 || len(journal.Entries) > maxBackupJournalEntries || checkBackupPath(snapshot) != nil {
		return errInvalidBackup
	}
	seen := map[string]backupJournalEntry{}
	// Validate every source and move pair first, so corrupt snapshots never cause partial restore.
	for _, entry := range journal.Entries {
		if !validBackupRelativePath(entry.Path) || seen[entry.Path].Path != "" || ensureBackupTarget(dataDir, entry.Path) != nil {
			return errInvalidBackup
		}
		seen[entry.Path] = entry
	}
	for _, entry := range journal.Entries {
		if entry.MoveTo != "" {
			destination, ok := seen[entry.MoveTo]
			if !validBackupMove(entry.Path, entry.MoveTo) || !ok || destination.MoveFrom != entry.Path || !entry.Existed || destination.Existed || entry.Size != destination.Size || entry.SHA256 != destination.SHA256 {
				return errInvalidBackup
			}
		}
		if entry.MoveFrom != "" {
			source, ok := seen[entry.MoveFrom]
			if !validBackupMove(entry.MoveFrom, entry.Path) || !ok || source.MoveTo != entry.Path || !source.Existed || entry.Existed || source.Size != entry.Size || source.SHA256 != entry.SHA256 {
				return errInvalidBackup
			}
		}
	}
	// Check all images before touching any target, but don't retain the
	// whole library in memory. Recheck each image when reading it to restore.
	for _, entry := range journal.Entries {
		if !entry.Existed {
			continue
		}
		raw, err := readBackupJournalImage(snapshot, entry)
		if err != nil {
			return err
		}
		if entry.MoveTo != "" {
			if err := validateBackupMoveRestore(dataDir, entry, raw); err != nil {
				return err
			}
		}
	}
	// Restore move pairs before ordinary targets, without overwriting a
	// newly created source or hiding an archive conflict.
	for _, entry := range journal.Entries {
		if entry.MoveTo != "" {
			raw, err := readBackupJournalImage(snapshot, entry)
			if err != nil {
				return err
			}
			if err := restoreBackupMove(dataDir, entry, raw); err != nil {
				return err
			}
		}
	}
	var result error
	for index := len(journal.Entries) - 1; index >= 0; index-- {
		entry := journal.Entries[index]
		if entry.MoveTo != "" || entry.MoveFrom != "" {
			continue
		}
		target := backupTarget(dataDir, entry.Path)
		if err := ensureBackupTarget(dataDir, entry.Path); err != nil {
			result = errors.Join(result, err)
			continue
		}
		if entry.Existed {
			raw, err := readBackupJournalImage(snapshot, entry)
			if err != nil {
				result = errors.Join(result, err)
				continue
			}
			if err := atomicWrite(target, raw, 0o600); err != nil {
				result = errors.Join(result, err)
			}
		} else if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	return result
}
func validateBackupMoveRestore(dataDir string, entry backupJournalEntry, original []byte) error {
	source, destination := backupTarget(dataDir, entry.Path), backupTarget(dataDir, entry.MoveTo)
	if ensureBackupTarget(dataDir, entry.Path) != nil || ensureBackupTarget(dataDir, entry.MoveTo) != nil {
		return errInvalidBackup
	}
	raw, err := os.ReadFile(source)
	if err == nil {
		// The original source proves the move did not consume it (or a prior
		// rollback already restored it). Leave any colliding archive untouched.
		if !bytes.Equal(raw, original) {
			return errInvalidBackup
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err = os.ReadFile(destination)
	if err == nil {
		if int64(len(raw)) != entry.Size || sha256Hex(raw) != entry.SHA256 {
			return errInvalidBackup
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
func restoreBackupMove(dataDir string, entry backupJournalEntry, original []byte) error {
	if err := validateBackupMoveRestore(dataDir, entry, original); err != nil {
		return err
	}
	source, destination := backupTarget(dataDir, entry.Path), backupTarget(dataDir, entry.MoveTo)
	if _, err := os.Lstat(source); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(destination); err == nil {
		return backupMoveNoReplace(destination, source)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Both names may be absent after an interrupted rollback. Create without
	// replacing anything that appeared after the preceding validation.
	file, err := os.CreateTemp(filepath.Dir(source), ".profile-restore-")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(0o600); err == nil {
		_, err = file.Write(original)
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return backupMoveNoReplace(name, source)
}
func (a *Application) recoverInterruptedBackupImports() error {
	root := filepath.Join(a.dataDir, "backup-import-recovery")
	if checkBackupPath(root) != nil {
		return errors.New("备份事务恢复目录路径无效")
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("无法读取备份事务恢复目录")
	}
	// Timestamp names sort in commit order. Never replay more than one outstanding
	// transaction: failed recovery blocks further writes within the same process.
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "snapshot-") {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if checkBackupPath(dir) != nil || !entry.IsDir() {
			return errors.New("备份事务恢复目录路径无效")
		}
		path := filepath.Join(dir, "journal.json")
		if checkBackupPath(path) != nil {
			return errors.New("备份事务恢复记录路径无效")
		}
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || len(raw) > 1<<20 {
			return errors.New("无法读取备份事务恢复记录")
		}
		journal, decodeErr := decodeManagedJournal(raw, dir)
		if decodeErr != nil {
			return errors.New("备份事务恢复记录损坏")
		}
		switch journal.State {
		case "prepared":
			if restoreBackupJournal(a.dataDir, dir, journal) != nil {
				return errors.New("备份事务恢复失败；为保护数据已停止启动")
			}
			journal.State = "rolled-back"
			if writeBackupJournal(dir, journal) != nil {
				return errors.New("备份事务恢复状态无法保存")
			}
		case "committed", "rolled-back", "staging":
		default:
			return errors.New("备份事务状态无效；为保护数据已停止启动")
		}
	}
	return nil
}
