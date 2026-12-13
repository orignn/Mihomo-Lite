package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	tunBundleMaxConfig    = 4 << 20
	tunBundleMaxResource  = 32 << 20
	tunBundleMaxTotal     = 128 << 20
	tunBundleMaxEncoded   = 180 << 20
	tunBundleMaxResources = 64
	tunBundleMaxEntries   = 1 << 20
)

var errTunResourceBundle = errors.New("TUN 资源包无效：不支持的配置、资源或超过安全限制")

// Only acquisition failures permit the ordinary-privilege proxy retry. Never
// inspect user-facing error text to decide whether to start another process.
type tunResourcePreparationError struct {
	index    int
	download bool
	status   int
}

func (e *tunResourcePreparationError) Error() string {
	if e.download {
		if e.status != 0 {
			return fmt.Sprintf("TUN 规则资源第 %d 项无法取得有效缓存或下载内容（服务器 HTTP %d）", e.index, e.status)
		}
		return fmt.Sprintf("TUN 规则资源第 %d 项无法取得有效缓存或下载内容", e.index)
	}
	return fmt.Sprintf("TUN 规则资源第 %d 项内容校验失败或超过安全限额", e.index)
}

type tunRuleResource struct {
	ID       string `json:"id"`
	Behavior string `json:"behavior"`
	Format   string `json:"format"`
	SHA256   string `json:"sha256"`
	Data     []byte `json:"data"`
}

type tunResourceBundle struct {
	Schema    int               `json:"schema"`
	Config    []byte            `json:"config"`
	Resources []tunRuleResource `json:"resources"`
}

type tunBundleSource struct {
	behavior, format, url, path string
	payload                     *yaml.Node
}

// prepareTunResourceBundle runs at ordinary privilege without a disk-cache root.
// Fetch must bound its response before returning; the callback owns transport limits.
// The helper MUST call unpackTunResourceBundle independently, write only returned
// IDs in its owned directory, and project the remaining configuration as usual.
func prepareTunResourceBundle(ctx context.Context, content []byte, fetch func(context.Context, string) ([]byte, error)) ([]byte, error) {
	return prepareTunResourceBundleFromCache(ctx, content, fetch, "")
}

// prepareTunResourceBundleFromCache first validates the exact declared regular
// cache under the launcher's data directory, like the pinned core's Initial().
// A missing/invalid cache may be fetched at ordinary privilege; no cache writes
// or background refresh are performed. Only normalized/hash-bound rule bytes,
// never the original paths or URLs, cross the privilege boundary.
func prepareTunResourceBundleFromCache(ctx context.Context, content []byte, fetch func(context.Context, string) ([]byte, error), dataDir string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := tunBundleDocument(content)
	if err != nil {
		return nil, errTunResourceBundle
	}
	defs := mappingValue(root, "rule-providers")
	var sources []tunBundleSource
	if defs != nil {
		if defs.Kind != yaml.MappingNode || len(defs.Content)/2 > tunBundleMaxResources {
			return nil, errTunResourceBundle
		}
		for i := 0; i < len(defs.Content); i += 2 {
			p, e := tunBundleParseSource(defs.Content[i+1])
			if e != nil {
				return nil, e
			}
			sources = append(sources, p)
		}
	}
	if err = tunBundleRuleReferences(root); err != nil {
		return nil, errTunResourceBundle
	}
	resources := make([]tunRuleResource, len(sources))
	// Bounded workers; stop on the first failure and join EVERY worker. Only
	// already observed real errors are diagnostic candidates; sibling cancellation
	// must not invent another failing resource index.
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	next, total := 0, 0
	failures := make([]error, len(sources))
	failed := false
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				if failed || workCtx.Err() != nil || next >= len(sources) {
					mu.Unlock()
					return
				}
				i := next
				next++
				mu.Unlock()
				p := sources[i]
				var data, normalized []byte
				var e error
				downloadFailed := false
				if p.payload != nil {
					data, e = yaml.Marshal(map[string]any{"payload": p.payload})
				} else {
					e = errTunResourceBundle
					if dataDir != "" && p.path != "" {
						cached, cacheErr := readTunCacheResourceContext(workCtx, dataDir, p.path)
						if cacheErr == nil {
							canonical, validationErr := tunBundleNormalize(workCtx, p.behavior, p.format, cached)
							if validationErr == nil {
								data, normalized, e = cached, canonical, nil
							}
						}
					}
					if e != nil {
						if workCtx.Err() != nil {
							return
						}
						if fetch != nil {
							data, e = fetch(workCtx, p.url)
						}
						downloadFailed = e != nil && !errors.Is(e, errTunRuleContent)
					}
				}
				if errors.Is(e, context.Canceled) && workCtx.Err() != nil || ctx.Err() != nil {
					return
				}
				if e == nil && (len(data) == 0 || len(data) > tunBundleMaxResource) {
					e = errTunResourceBundle
				}
				mu.Lock()
				if e == nil {
					total += len(data)
					if total > tunBundleMaxTotal {
						e = errTunResourceBundle
					}
				}
				mu.Unlock()
				if e == nil {
					if normalized != nil {
						data = normalized
					} else {
						data, e = tunBundleNormalize(workCtx, p.behavior, p.format, data)
					}
				}
				if e == nil && len(data) > tunBundleMaxResource {
					e = errTunResourceBundle
				}
				if errors.Is(e, context.Canceled) && workCtx.Err() != nil || ctx.Err() != nil {
					return
				}
				mu.Lock()
				if e != nil {
					if errors.Is(e, errConnectionCancelled) {
						failures[i] = errConnectionCancelled
					} else {
						failure := &tunResourcePreparationError{index: i + 1, download: downloadFailed}
						var status *tunRuleHTTPStatusError
						if errors.As(e, &status) {
							failure.status = status.code
						}
						failures[i] = failure
					}
					failed = true
					cancel()
				} else {
					format := "text"
					if p.format == "mrs" {
						format = "mrs"
					}
					sum := sha256.Sum256(data)
					resources[i] = tunRuleResource{ID: fmt.Sprintf("r%04d", i), Behavior: p.behavior, Format: format, SHA256: hex.EncodeToString(sum[:]), Data: data}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for _, e := range failures {
		if errors.Is(e, errConnectionCancelled) {
			return nil, e
		}
	}
	// A confirmed content/limit rejection must not be hidden behind a lower
	// acquisition index and accidentally enable another download attempt.
	for _, e := range failures {
		var rejected *tunResourcePreparationError
		if errors.As(e, &rejected) && !rejected.download {
			return nil, e
		}
	}
	for _, e := range failures {
		if e != nil {
			return nil, e
		}
	}
	for i, r := range resources {
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, pair := range [][2]string{{"type", "file"}, {"behavior", r.Behavior}, {"format", r.Format}, {"path", r.ID}} {
			n.Content = append(n.Content, tunBundleString(pair[0]), tunBundleString(pair[1]))
		}
		defs.Content[i*2+1] = n
	}
	config, err := yaml.Marshal(root)
	if err != nil || len(config) > tunBundleMaxConfig {
		return nil, errTunResourceBundle
	}
	out, err := json.Marshal(tunResourceBundle{Schema: 1, Config: config, Resources: resources})
	if err != nil || len(out) > tunBundleMaxEncoded {
		return nil, errTunResourceBundle
	}
	// Self-check is defense in depth, not a substitute for helper validation.
	if _, _, err = unpackTunResourceBundle(out); err != nil {
		return nil, err
	}
	return out, nil
}

func tunBundleString(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}

func tunBundleDocument(data []byte) (*yaml.Node, error) {
	if len(data) == 0 || len(data) > tunBundleMaxConfig || !utf8.Valid(data) {
		return nil, errTunResourceBundle
	}
	return tunRuleProviderDocument(data)
}

func tunBundleParseSource(n *yaml.Node) (tunBundleSource, error) {
	var p tunBundleSource
	m, e := tunReadMapping(n, "TUN 资源", []string{"type", "behavior", "format", "url", "path", "interval", "header", "payload", "size-limit", "proxy"})
	if e != nil {
		return p, errTunResourceBundle
	}
	kind, _ := tunReadString(m["type"], 16)
	p.behavior, _ = tunReadString(m["behavior"], 16)
	p.format = "yaml"
	if m["format"] != nil {
		p.format, _ = tunReadString(m["format"], 16)
	}
	if !tunStringIn(p.behavior, []string{"domain", "ipcidr", "classical"}) || !tunStringIn(p.format, []string{"yaml", "text", "mrs"}) {
		return p, errTunResourceBundle
	}
	if p.format == "mrs" && p.behavior == "classical" {
		return p, errTunResourceBundle
	}
	switch kind {
	case "inline":
		if len(m) > 4 || m["url"] != nil || m["path"] != nil || m["interval"] != nil || m["header"] != nil || m["size-limit"] != nil || m["proxy"] != nil {
			return p, errTunResourceBundle
		}
		if _, e = tunReadSequence(m["payload"], "TUN 资源", tunBundleMaxEntries); e != nil {
			return p, errTunResourceBundle
		}
		p.payload = m["payload"]
		p.format = "yaml"
	case "http":
		if m["payload"] != nil {
			return p, errTunResourceBundle
		}
		// A URL-only callback cannot faithfully carry request headers or proxy options.
		// Reject these instead of silently changing the download's meaning.
		if m["header"] != nil || m["proxy"] != nil {
			return p, errTunResourceBundle
		}
		p.url, _ = tunReadString(m["url"], 8192)
		if _, e = normalizeSubscriptionURL(p.url); e != nil {
			return p, errTunResourceBundle
		}
		if m["path"] != nil {
			var ok bool
			p.path, ok = tunReadString(m["path"], 4096)
			if !ok || !validTunCachePath(p.path) {
				return p, errTunResourceBundle
			}
		}
		for _, key := range []string{"interval", "size-limit"} {
			if v := m[key]; v != nil {
				if v.Kind != yaml.ScalarNode || v.ShortTag() != "!!int" || len(v.Value) > 12 || strings.Trim(v.Value, "0123456789") != "" {
					return p, errTunResourceBundle
				}
			}
		}
	default:
		return p, errTunResourceBundle
	}
	return p, nil
}

// unpackTunResourceBundle accepts no raw YAML compatibility path. Strict JSON
// keys are checked before unmarshalling (including duplicate and case variants).
func unpackTunResourceBundle(data []byte) (config []byte, resources []tunRuleResource, err error) {
	fail := func() ([]byte, []tunRuleResource, error) { return nil, nil, errTunResourceBundle }
	if len(data) == 0 || len(data) > tunBundleMaxEncoded || !utf8.Valid(data) {
		return fail()
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tunBundleJSON(dec) != nil {
		return fail()
	}
	if _, e := dec.Token(); e != io.EOF {
		return fail()
	}
	var b tunResourceBundle
	dec = json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&b) != nil || b.Schema != 1 || b.Config == nil || b.Resources == nil || len(b.Resources) > tunBundleMaxResources {
		return fail()
	}
	root, e := tunBundleDocument(b.Config)
	if e != nil {
		return fail()
	}
	if tunBundleRuleReferences(root) != nil {
		return fail()
	}
	defs := mappingValue(root, "rule-providers")
	count := 0
	if defs != nil {
		if defs.Kind != yaml.MappingNode {
			return fail()
		}
		count = len(defs.Content) / 2
	}
	if count != len(b.Resources) {
		return fail()
	}
	total := 0
	for i, r := range b.Resources {
		if r.ID != fmt.Sprintf("r%04d", i) || !tunStringIn(r.Format, []string{"text", "mrs"}) || !tunStringIn(r.Behavior, []string{"domain", "ipcidr", "classical"}) || len(r.Data) == 0 || len(r.Data) > tunBundleMaxResource {
			return fail()
		}
		total += len(r.Data)
		if total > tunBundleMaxTotal {
			return fail()
		}
		sum := sha256.Sum256(r.Data)
		if r.SHA256 != hex.EncodeToString(sum[:]) {
			return fail()
		}
		p, e := tunReadMapping(defs.Content[i*2+1], "TUN 资源", []string{"type", "behavior", "format", "path"})
		if e != nil || len(p) != 4 {
			return fail()
		}
		for key, want := range map[string]string{"type": "file", "behavior": r.Behavior, "format": r.Format, "path": r.ID} {
			got, ok := tunReadString(p[key], 128)
			if !ok || got != want {
				return fail()
			}
		}
		normalized, e := tunBundleNormalize(context.Background(), r.Behavior, r.Format, r.Data)
		if e != nil || !bytes.Equal(normalized, r.Data) {
			return fail()
		}
	}
	return b.Config, b.Resources, nil
}

// Validate the exact schema and allocation limits before reflection unmarshalling.
// In particular, millions of tiny resource objects must never grow an unbounded
// []tunRuleResource before the 64-resource check is reached.
func tunBundleJSON(dec *json.Decoder) error {
	total := 0
	return tunBundleJSONObject(dec, false, &total)
}

func tunBundleJSONObject(dec *json.Decoder, resource bool, total *int) error {
	t, e := dec.Token()
	if e != nil || t != json.Delim('{') {
		return errTunResourceBundle
	}
	seen := map[string]bool{}
	allowed := []string{"schema", "config", "resources"}
	if resource {
		allowed = []string{"id", "behavior", "format", "sha256", "data"}
	}
	for dec.More() {
		token, e := dec.Token()
		if e != nil {
			return errTunResourceBundle
		}
		key, ok := token.(string)
		if !ok || seen[key] || !tunStringIn(key, allowed) {
			return errTunResourceBundle
		}
		seen[key] = true
		if key == "resources" {
			token, e = dec.Token()
			if e != nil || token != json.Delim('[') {
				return errTunResourceBundle
			}
			count := 0
			for dec.More() {
				if count >= tunBundleMaxResources {
					return errTunResourceBundle
				}
				if tunBundleJSONObject(dec, true, total) != nil {
					return errTunResourceBundle
				}
				count++
			}
			token, e = dec.Token()
			if e != nil || token != json.Delim(']') {
				return errTunResourceBundle
			}
			continue
		}
		token, e = dec.Token()
		if e != nil {
			return errTunResourceBundle
		}
		if key == "schema" {
			if token != float64(1) {
				return errTunResourceBundle
			}
			continue
		}
		value, ok := token.(string)
		if !ok {
			return errTunResourceBundle
		}
		switch key {
		case "config", "data":
			limit := tunBundleMaxResource
			if key == "config" {
				limit = tunBundleMaxConfig
			}
			// Reject encoded oversize before unmarshalling can allocate a second
			// copy of the resource bytes.
			if len(value) == 0 || len(value) > ((limit+2)/3)*4 {
				return errTunResourceBundle
			}
			size, ok := tunBundleBase64Size(value, limit)
			if !ok || size == 0 {
				return errTunResourceBundle
			}
			if key == "data" {
				*total += size
				if *total > tunBundleMaxTotal {
					return errTunResourceBundle
				}
			}
		case "id":
			if len(value) != 5 || value[0] != 'r' || strings.Trim(value[1:], "0123456789") != "" {
				return errTunResourceBundle
			}
		case "behavior":
			if !tunStringIn(value, []string{"domain", "ipcidr", "classical"}) {
				return errTunResourceBundle
			}
		case "format":
			if !tunStringIn(value, []string{"text", "mrs"}) {
				return errTunResourceBundle
			}
		case "sha256":
			if len(value) != 64 || strings.Trim(value, "0123456789abcdef") != "" {
				return errTunResourceBundle
			}
		default:
			return errTunResourceBundle
		}
	}
	t, e = dec.Token()
	if e != nil || t != json.Delim('}') || len(seen) != len(allowed) {
		return errTunResourceBundle
	}
	return nil
}

// Strict padded base64 with no CR/LF: json.Marshal produces this exact alphabet.
// Compute decoded size without allocating decoded bytes; the standard decoder
// still independently decodes the bytes when unmarshalling the envelope.
func tunBundleBase64Size(s string, limit int) (int, bool) {
	if len(s) == 0 || len(s)%4 != 0 || len(s) > ((limit+2)/3)*4 {
		return 0, false
	}
	padding := 0
	if s[len(s)-1] == '=' {
		padding++
		if len(s) > 1 && s[len(s)-2] == '=' {
			padding++
		}
	}
	for i := 0; i < len(s)-padding; i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/') {
			return 0, false
		}
	}
	size := len(s)/4*3 - padding
	return size, size <= limit
}

func tunBundleRuleReferences(root *yaml.Node) error {
	defs := mappingValue(root, "rule-providers")
	names := map[string]bool{}
	if defs != nil {
		m, e := tunReadMapping(defs, "TUN 资源", nil)
		if e != nil || len(m) > tunBundleMaxResources {
			return errTunResourceBundle
		}
		for name := range m {
			if strings.ContainsAny(name, ",\r\n") || strings.TrimSpace(name) != name {
				return errTunResourceBundle
			}
			names[name] = true
		}
	}
	rules := mappingValue(root, "rules")
	if rules == nil {
		return nil
	}
	seq, e := tunReadSequence(rules, "TUN 规则", tunMaxRules)
	if e != nil {
		return errTunResourceBundle
	}
	for _, n := range seq {
		s, ok := tunReadString(n, 4096)
		if !ok {
			return errTunResourceBundle
		}
		parts := strings.Split(s, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		if parts[0] == "RULE-SET" {
			if len(parts) < 3 || len(parts) > 4 || !names[parts[1]] || parts[2] == "" || (len(parts) == 4 && parts[3] != "no-resolve") {
				return errTunResourceBundle
			}
		}
	}
	return nil
}

// All non-MRS payloads become canonical text. This removes YAML parser variance
// at the helper/core boundary and preserves domain provider wildcard semantics.
func tunBundleNormalize(ctx context.Context, behavior, format string, data []byte) ([]byte, error) {
	if format == "mrs" {
		if e := validateTunMRS(ctx, behavior, data); e != nil {
			return nil, e
		}
		return data, nil
	}
	if len(data) == 0 || len(data) > tunBundleMaxResource || !utf8.Valid(data) {
		return nil, errTunResourceBundle
	}
	var values []string
	if format == "yaml" {
		// Resource payloads have their own 32 MiB bound, not the config's 4 MiB bound.
		root, e := tunRuleProviderDocument(data)
		if e != nil {
			return nil, errTunResourceBundle
		}
		m, e := tunReadMapping(root, "TUN 资源", []string{"payload"})
		if e != nil || len(m) != 1 {
			return nil, errTunResourceBundle
		}
		seq, e := tunReadSequence(m["payload"], "TUN 资源", tunBundleMaxEntries)
		if e != nil {
			return nil, errTunResourceBundle
		}
		for _, n := range seq {
			v, ok := tunReadString(n, 4096)
			if !ok {
				return nil, errTunResourceBundle
			}
			values = append(values, v)
		}
	} else if format == "text" {
		for _, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
				continue
			}
			if len(values) >= tunBundleMaxEntries {
				return nil, errTunResourceBundle
			}
			values = append(values, line)
		}
	} else {
		return nil, errTunResourceBundle
	}
	if len(values) == 0 {
		return nil, errTunResourceBundle
	}
	var out strings.Builder
	for _, v := range values {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		v = strings.TrimSpace(v)
		if v == "" || len(v) > 4096 {
			return nil, errTunResourceBundle
		}
		for _, r := range v {
			if !unicode.IsPrint(r) {
				return nil, errTunResourceBundle
			}
		}
		switch behavior {
		case "domain":
			if !tunBundleDomain(v) {
				return nil, errTunResourceBundle
			}
		case "ipcidr":
			if _, e := netip.ParsePrefix(v); e != nil {
				return nil, errTunResourceBundle
			}
		case "classical":
			if !tunBundleClassical(v) {
				return nil, errTunResourceBundle
			}
		default:
			return nil, errTunResourceBundle
		}
		out.WriteString(v)
		out.WriteByte('\n')
		if out.Len() > tunBundleMaxResource {
			return nil, errTunResourceBundle
		}
	}
	return []byte(out.String()), nil
}

func tunBundleDomain(v string) bool {
	if v == "" || len(v) > 253 || strings.HasSuffix(v, ".") || strings.ContainsAny(v, ",/#\\:") {
		return false
	}
	parts := strings.Split(v, ".")
	for i, p := range parts {
		if p == "" {
			if i == 0 && len(parts) > 1 {
				continue
			}
			return false
		}
		if p == "+" {
			if i == 0 && len(parts) > 1 {
				continue
			}
			return false
		}
		if p == "*" {
			continue
		}
		if strings.ContainsAny(p, "*+") {
			return false
		}
		for _, r := range p {
			if unicode.IsSpace(r) || !unicode.IsPrint(r) {
				return false
			}
		}
	}
	return true
}

// Explicit allowlist: no GEO*, RULE-SET, SUB-RULE or nested boolean expressions
// can reach the core parser and initiate auxiliary resource downloads.
func tunBundleClassical(v string) bool {
	// Provider payload has no target. These are native Mihomo forms, not the
	// reduced launcher's DOMAIN-only whitelist. Preserve exact text and let the
	// pinned core apply the same matching semantics as system-proxy mode.
	parts := strings.Split(v, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if len(parts) < 2 || parts[1] == "" {
		return false
	}
	kind := strings.ToUpper(parts[0])
	switch kind {
	case "DOMAIN", "DOMAIN-SUFFIX":
		return len(parts) == 2 && tunDNSName(parts[1])
	case "DOMAIN-KEYWORD":
		return (len(parts) == 2 || len(parts) == 3 && parts[2] == "no-resolve") && tunDomainKeywordPattern.MatchString(parts[1])
	case "IP-CIDR", "IP-CIDR6", "SRC-IP-CIDR":
		p, e := netip.ParsePrefix(parts[1])
		if e != nil || kind == "IP-CIDR6" && !p.Addr().Is6() {
			return false
		}
		return len(parts) == 2 || len(parts) == 3 && (parts[2] == "no-resolve" || kind != "SRC-IP-CIDR" && parts[2] == "src")
	case "SRC-PORT", "DST-PORT":
		return len(parts) == 2 && tunNativePort(parts[1])
	case "NETWORK":
		return len(parts) == 2 && (strings.EqualFold(parts[1], "tcp") || strings.EqualFold(parts[1], "udp"))
	case "PROCESS-NAME", "PROCESS-PATH":
		return len(parts) == 2
	default:
		return false
	}
}

func tunNativePort(value string) bool {
	for _, part := range strings.Split(value, "/") {
		parts := strings.Split(part, "-")
		if len(parts) > 2 {
			return false
		}
		last := -1
		for _, text := range parts {
			n, err := strconv.Atoi(text)
			if err != nil || n < 1 || n > 65535 || n < last {
				return false
			}
			last = n
		}
	}
	return true
}
