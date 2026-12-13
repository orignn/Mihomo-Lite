package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestTunResourceBundleRoundTrip(t *testing.T) {
	input := []byte("rules:\n - RULE-SET,first,DIRECT,no-resolve\n - RULE-SET,second,REJECT\n - MATCH,DIRECT\nrule-providers:\n first:\n  type: http\n  url: https://example.invalid/public-rules\n  path: old-cache/rules.yaml\n  interval: 1234\n  behavior: domain\n second:\n  type: inline\n  behavior: classical\n  payload: [DOMAIN,example.invalid]\n")
	// Use an explicit quoted rule since the inline YAML list otherwise has two entries.
	input = bytes.ReplaceAll(input, []byte("payload: [DOMAIN,example.invalid]"), []byte("payload: ['DOMAIN,example.invalid']"))
	out, e := prepareTunResourceBundle(context.Background(), input, func(context.Context, string) ([]byte, error) {
		return []byte("payload:\n - '+.example.invalid'\n - '*.a.*.invalid'\n - '.suffix.invalid'\n"), nil
	})
	if e != nil {
		t.Fatal(e)
	}
	config, res, e := unpackTunResourceBundle(out)
	if e != nil {
		t.Fatal(e)
	}
	if len(res) != 2 || res[0].ID != "r0000" || res[1].ID != "r0001" || res[0].Format != "text" {
		t.Fatal("resource identity")
	}
	if !bytes.Contains(config, []byte("RULE-SET,first,DIRECT,no-resolve")) || !bytes.Contains(config, []byte("RULE-SET,second,REJECT")) {
		t.Fatal("rule ordering/options changed")
	}
	for _, forbidden := range []string{"https:", "old-cache", "interval:", "payload:", "url:"} {
		if bytes.Contains(config, []byte(forbidden)) {
			t.Fatal("source metadata retained")
		}
	}
	if string(res[0].Data) != "+.example.invalid\n*.a.*.invalid\n.suffix.invalid\n" {
		t.Fatal("native wildcard semantics changed")
	}
}

func tunBundleTestEnvelope(t *testing.T) []byte {
	t.Helper()
	out, e := prepareTunResourceBundle(context.Background(), []byte("rule-providers:\n p:\n  type: inline\n  behavior: domain\n  payload: [example.invalid]\nrules: ['RULE-SET,p,DIRECT']\n"), nil)
	if e != nil {
		t.Fatal(e)
	}
	return out
}

func TestTunResourceBundleRejectsEnvelopeMutation(t *testing.T) {
	good := tunBundleTestEnvelope(t)
	for name, mutate := range map[string]func(*tunResourceBundle){
		"schema": func(b *tunResourceBundle) { b.Schema = 2 }, "id": func(b *tunResourceBundle) { b.Resources[0].ID = "../r0000" },
		"hash": func(b *tunResourceBundle) { b.Resources[0].SHA256 = strings.Repeat("0", 64) }, "behavior": func(b *tunResourceBundle) { b.Resources[0].Behavior = "ipcidr" },
		"format": func(b *tunResourceBundle) { b.Resources[0].Format = "yaml" }, "unbound": func(b *tunResourceBundle) { b.Resources = append(b.Resources, b.Resources[0]) },
		"path": func(b *tunResourceBundle) { b.Config = bytes.ReplaceAll(b.Config, []byte("r0000"), []byte("other")) },
		"url": func(b *tunResourceBundle) {
			b.Config = append(b.Config, []byte("unknown: x\n")...)
			b.Config = bytes.ReplaceAll(b.Config, []byte("type: file"), []byte("type: http\n        url: https://example.invalid/unused"))
		},
		"alias": func(b *tunResourceBundle) { b.Config = []byte("a: &x {key: value}\nb: *x\n") },
		"noncanonical": func(b *tunResourceBundle) {
			b.Resources[0].Data = []byte(" example.invalid\n")
			h := sha256.Sum256(b.Resources[0].Data)
			b.Resources[0].SHA256 = hex.EncodeToString(h[:])
		},
	} {
		t.Run(name, func(t *testing.T) {
			var b tunResourceBundle
			if e := json.Unmarshal(good, &b); e != nil {
				t.Fatal(e)
			}
			mutate(&b)
			data, _ := json.Marshal(b)
			if _, _, e := unpackTunResourceBundle(data); e == nil {
				t.Fatal("accepted malformed binding")
			}
		})
	}
	for _, bad := range [][]byte{bytes.Replace(good, []byte(`"schema":1`), []byte(`"schema":1,"schema":1`), 1), bytes.Replace(good, []byte(`"schema":1`), []byte(`"Schema":1`), 1), bytes.Replace(good, []byte(`"schema":1`), []byte(`"schema":1,"unknown":0`), 1), append(append([]byte(nil), good...), []byte("{}")...)} {
		if _, _, e := unpackTunResourceBundle(bad); e == nil {
			t.Fatal("accepted ambiguous JSON")
		}
	}
}

func TestTunResourceBundleJSONPreallocationLimits(t *testing.T) {
	good := tunBundleTestEnvelope(t)
	for _, bad := range []string{
		`{"schema":1,"config":"eA==","resources":[` + strings.TrimSuffix(strings.Repeat(`{},`, 65), ",") + `]}`,
		`{"schema":1,"config":[],"resources":[]}`,
		`{"schema":"1","config":"eA==","resources":[]}`,
		`{"schema":1,"config":"eA==","resources":{}}`,
		`{"schema":1,"config":"eA==","resources":[{"id":"r0000","behavior":"domain","format":"text","sha256":"` + strings.Repeat("0", 64) + `","data":null}]}`,
	} {
		if e := tunBundleJSON(json.NewDecoder(strings.NewReader(bad))); e == nil {
			t.Fatal("accepted unbounded or mistyped JSON")
		}
	}
	var envelope tunResourceBundle
	if e := json.Unmarshal(good, &envelope); e != nil {
		t.Fatal(e)
	}
	for len(envelope.Resources) < 65 {
		envelope.Resources = append(envelope.Resources, envelope.Resources[0])
	}
	oversizedArray, _ := json.Marshal(envelope)
	if e := tunBundleJSON(json.NewDecoder(bytes.NewReader(oversizedArray))); e == nil {
		t.Fatal("accepted 65 fully formed resources before decode")
	}
	if e := tunBundleJSON(json.NewDecoder(bytes.NewReader(good))); e != nil {
		t.Fatal("valid schema rejected")
	}
	// Small synthetic limits exercise exact padded decoded lengths, including the
	// one/two-byte overrun hidden within the same base64 encoded-length bucket.
	for _, test := range []struct {
		s           string
		limit, size int
		ok          bool
	}{
		{"YQ==", 1, 1, true}, {"YWI=", 2, 2, true}, {"YWJj", 3, 3, true}, {"YWI=", 1, 2, false}, {"YWJj", 2, 3, false}, {"YWJjZA==", 3, 4, false}, {"YQ=", 3, 0, false}, {"Y===", 3, 0, false}, {"YQ\n=", 3, 0, false},
	} {
		n, ok := tunBundleBase64Size(test.s, test.limit)
		if ok != test.ok || (ok && n != test.size) {
			t.Fatal("base64 size boundary")
		}
	}
	total := tunBundleMaxTotal
	resource := `{"id":"r0000","behavior":"domain","format":"text","sha256":"` + strings.Repeat("0", 64) + `","data":"YQ=="}`
	if e := tunBundleJSONObject(json.NewDecoder(strings.NewReader(resource)), true, &total); e == nil {
		t.Fatal("accepted aggregate overflow before decode")
	}
	// The production config cap is checked before []byte decode allocation.
	oversized := `{"schema":1,"config":"` + strings.Repeat("A", ((tunBundleMaxConfig+2)/3)*4) + `","resources":[]}`
	if e := tunBundleJSON(json.NewDecoder(strings.NewReader(oversized))); e == nil {
		t.Fatal("accepted base64 config beyond decoded cap")
	}
}

func tunTestCacheProviderInput(path string) []byte {
	return []byte(fmt.Sprintf("rule-providers:\n p:\n  type: http\n  behavior: domain\n  format: text\n  path: %q\n  url: https://example.invalid/rules\nrules: ['RULE-SET,p,DIRECT']\n", path))
}

func TestTunResourceBundleUsesExactCacheBeforeFetch(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "ruleset"), 0700); err != nil {
		t.Fatal(err)
	}
	want := []byte("example.invalid\n")
	cache := filepath.Join(dir, "ruleset", "cached.list")
	if err := os.WriteFile(cache, want, 0600); err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int32
	for _, path := range []string{"./ruleset/cached.list", "ruleset/cached.list"} {
		out, err := prepareTunResourceBundleFromCache(context.Background(), tunTestCacheProviderInput(path), func(context.Context, string) ([]byte, error) {
			fetched.Add(1)
			return nil, errors.New("network unavailable")
		}, dir)
		if err != nil {
			t.Fatal(err)
		}
		config, resources, err := unpackTunResourceBundle(out)
		if err != nil || len(resources) != 1 || !bytes.Equal(resources[0].Data, want) {
			t.Fatalf("exact cache: %v", err)
		}
		if bytes.Contains(config, []byte("cached.list")) || bytes.Contains(config, []byte("example.invalid/rules")) {
			t.Fatal("source path or URL crossed boundary")
		}
	}
	if fetched.Load() != 0 {
		t.Fatal("valid exact cache triggered network access")
	}
	got, err := os.ReadFile(cache)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("cache was modified")
	}
}

func TestTunResourceBundleRejectsUnsafeCachePaths(t *testing.T) {
	for _, path := range []string{"../outside", ".\\outside", "/absolute", `C:\\outside`, "ruleset//cached.list", "ruleset/../cached.list", "././rules", "rules/cache:stream", "rules/NUL.list", "rules/CON", "rules/cache. ", "rules/cache.", "rules/COM¹.dat", "rules/\x00bad"} {
		var fetched atomic.Int32
		if _, err := prepareTunResourceBundleFromCache(context.Background(), tunTestCacheProviderInput(path), func(context.Context, string) ([]byte, error) { fetched.Add(1); return []byte("example.invalid\n"), nil }, t.TempDir()); err == nil {
			t.Fatalf("accepted unsafe cache path %q", path)
		}
		if fetched.Load() != 0 {
			t.Fatal("unsafe source reached network")
		}
	}
}

func TestTunResourceBundleInvalidCacheCanFetchButDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "cached.list")
	bad := []byte("not a valid domain!\n")
	if err := os.WriteFile(cache, bad, 0600); err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int32
	out, err := prepareTunResourceBundleFromCache(context.Background(), tunTestCacheProviderInput("cached.list"), func(context.Context, string) ([]byte, error) { fetched.Add(1); return []byte("example.invalid\n"), nil }, dir)
	if err != nil {
		t.Fatal(err)
	}
	_, resources, err := unpackTunResourceBundle(out)
	if err != nil || len(resources) != 1 || string(resources[0].Data) != "example.invalid\n" || fetched.Load() != 1 {
		t.Fatal("invalid cache masked valid response")
	}
	got, err := os.ReadFile(cache)
	if err != nil || !bytes.Equal(got, bad) {
		t.Fatal("read-only preparation overwrote cache")
	}
}

func TestTunResourceBundleCacheCancellation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cached.list"), []byte("example.invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var fetched atomic.Int32
	if _, err := prepareTunResourceBundleFromCache(ctx, tunTestCacheProviderInput("cached.list"), func(context.Context, string) ([]byte, error) { fetched.Add(1); return nil, nil }, dir); err != context.Canceled {
		t.Fatal("cancelled intent used a cache")
	}
	if fetched.Load() != 0 {
		t.Fatal("cancelled intent reached network")
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	if _, err := prepareTunResourceBundleFromCache(ctx, tunTestCacheProviderInput("missing.list"), func(context.Context, string) ([]byte, error) { cancel(); return []byte("example.invalid\n"), nil }, dir); err != context.Canceled {
		t.Fatal("late response survived cancellation")
	}
}

func TestTunResourceBundleRejectsUnsafeSources(t *testing.T) {
	for _, provider := range []string{"type: file\n  behavior: domain\n  path: example.yaml", "type: http\n  behavior: domain\n  url: https://example.invalid/rules\n  header: {X-Test: [test]}", "type: inline\n  behavior: classical\n  payload: ['GEOSITE,cn']", "type: inline\n  behavior: classical\n  payload: ['AND,((GEOSITE,cn),(NETWORK,TCP))']"} {
		input := []byte("rule-providers:\n p:\n  " + provider + "\nrules: ['RULE-SET,p,DIRECT']\n")
		if _, e := prepareTunResourceBundle(context.Background(), input, nil); e == nil {
			t.Fatal("accepted unsafe provider")
		}
	}
	if _, e := prepareTunResourceBundle(context.Background(), bytes.Repeat([]byte("#"), tunBundleMaxConfig+1), nil); e == nil {
		t.Fatal("oversize config")
	}
	if _, e := prepareTunResourceBundle(context.Background(), []byte("rules: ['RULE-SET,missing,DIRECT']\n"), nil); e == nil {
		t.Fatal("unbound rule")
	}
	if _, e := prepareTunResourceBundle(context.Background(), []byte("rule-providers: {}\nrule-providers: {}\n"), nil); e == nil {
		t.Fatal("duplicate YAML")
	}
}

func TestTunResourceBundleFourDownloadWorkers(t *testing.T) {
	var input strings.Builder
	input.WriteString("rule-providers:\n")
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&input, " p%d:\n  type: http\n  behavior: domain\n  format: text\n  url: https://example.invalid/%d\n", i, i)
	}
	var active, maximum atomic.Int32
	gate := make(chan struct{})
	started := make(chan struct{}, 12)
	done := make(chan error, 1)
	go func() {
		_, e := prepareTunResourceBundle(context.Background(), []byte(input.String()), func(ctx context.Context, _ string) ([]byte, error) {
			n := active.Add(1)
			defer active.Add(-1)
			for old := maximum.Load(); n > old; old = maximum.Load() {
				if maximum.CompareAndSwap(old, n) {
					break
				}
			}
			started <- struct{}{}
			select {
			case <-gate:
				return []byte("example.invalid\n"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		done <- e
	}()
	for i := 0; i < 4; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			close(gate)
			t.Fatal("workers did not start")
		}
	}
	if maximum.Load() != 4 {
		close(gate)
		t.Fatal("worker limit")
	}
	close(gate)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if maximum.Load() > 4 {
		t.Fatal("download concurrency exceeded")
	}
}

func tunMRSTestHeader(behavior byte, count int64) *bytes.Buffer {
	b := new(bytes.Buffer)
	b.Write([]byte{'M', 'R', 'S', 1, behavior})
	binary.Write(b, binary.BigEndian, count)
	binary.Write(b, binary.BigEndian, int64(0))
	b.WriteByte(1)
	return b
}
func tunMRSTestCompress(t *testing.T, raw []byte) []byte {
	t.Helper()
	enc, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if e != nil {
		t.Fatal(e)
	}
	defer enc.Close()
	return enc.EncodeAll(raw, nil)
}

// Same BFS/LOUDS encoding as the pinned upstream DomainSet writer, independently
// generated here so validators are checked on actual valid branching trees.
func tunMRSTestDomainRaw(values []string) []byte {
	type node struct {
		terminal bool
		children map[byte]*node
	}
	root := &node{children: map[byte]*node{}}
	for _, v := range values {
		if strings.HasPrefix(v, ".") {
			v = "+" + v
		}
		runes := []rune(v)
		for a, b := 0, len(runes)-1; a < b; a, b = a+1, b-1 {
			runes[a], runes[b] = runes[b], runes[a]
		}
		cur := root
		for _, c := range []byte(string(runes)) {
			if cur.children[c] == nil {
				cur.children[c] = &node{children: map[byte]*node{}}
			}
			cur = cur.children[c]
		}
		cur.terminal = true
	}
	var leaves, bitmap []uint64
	var labels []byte
	queue := []*node{root}
	pos := 0
	set := func(words *[]uint64, index int) {
		for len(*words) <= index/64 {
			*words = append(*words, 0)
		}
		(*words)[index/64] |= 1 << uint(index%64)
	}
	for i := 0; i < len(queue); i++ {
		n := queue[i]
		if n.terminal {
			set(&leaves, i)
		}
		var keys []int
		for c := range n.children {
			keys = append(keys, int(c))
		}
		sort.Ints(keys)
		for _, c := range keys {
			labels = append(labels, byte(c))
			queue = append(queue, n.children[byte(c)])
			pos++
		}
		set(&bitmap, pos)
		pos++
	}
	b := tunMRSTestHeader(0, int64(len(values)))
	for _, words := range [][]uint64{leaves, bitmap} {
		binary.Write(b, binary.BigEndian, int64(len(words)))
		for _, word := range words {
			binary.Write(b, binary.BigEndian, word)
		}
	}
	binary.Write(b, binary.BigEndian, int64(len(labels)))
	b.Write(labels)
	return b.Bytes()
}

func TestTunBundleNormalizeClassicalNativeForms(t *testing.T) {
	for _, rule := range []string{
		"DOMAIN-SUFFIX,example.invalid",
		"domain-suffix,example.invalid",
		"DST-PORT,443",
		"SRC-PORT,12345",
		"IP-CIDR,192.0.2.0/24,no-resolve",
		"SRC-IP-CIDR,192.0.2.1/32",
		"NETWORK,tcp",
		"PROCESS-NAME,example.exe",
		"DOMAIN-KEYWORD,example,no-resolve",
	} {
		out, err := tunBundleNormalize(context.Background(), "classical", "text", []byte(rule+"\n"))
		if err != nil || !strings.HasSuffix(string(out), "\n") {
			t.Fatalf("native classical form rejected: %v", err)
		}
	}
	for _, rule := range []string{"MATCH,DIRECT", "RULE-SET,other", "SUB-RULE,sub", "AND,((DOMAIN,example.invalid))", "DST-PORT,0"} {
		if _, err := tunBundleNormalize(context.Background(), "classical", "text", []byte(rule)); err == nil {
			t.Fatalf("unsafe/invalid form accepted")
		}
	}
}

func TestTunMRSValidAndMalformed(t *testing.T) {
	domain := tunMRSTestDomainRaw([]string{"example.invalid", ".suffix.invalid", "*.wild.invalid", "a.invalid", "b.invalid"})
	ip := tunMRSTestHeader(1, 2)
	binary.Write(ip, binary.BigEndian, int64(2))
	for _, s := range []string{"10.0.0.0", "10.0.0.255", "2001:db8::", "2001:db8::ffff"} {
		a := netip.MustParseAddr(s).As16()
		ip.Write(a[:])
	}
	for _, test := range []struct {
		behavior string
		raw      []byte
	}{{"domain", domain}, {"ipcidr", ip.Bytes()}} {
		data := tunMRSTestCompress(t, test.raw)
		if e := validateTunMRS(context.Background(), test.behavior, data); e != nil {
			t.Fatalf("valid %s: %v", test.behavior, e)
		}
		for _, mutate := range []func([]byte) []byte{
			func(b []byte) []byte { b[3] = 2; return b }, func(b []byte) []byte { b[4] = 2; return b }, func(b []byte) []byte { b[5] = 0x7f; return b }, func(b []byte) []byte { b[20] = 1; return b }, func(b []byte) []byte { b[21] = 2; return b }, func(b []byte) []byte { return b[:len(b)-1] }, func(b []byte) []byte { return append(b, 0) }, func(b []byte) []byte { b[22] = 0x7f; return b },
		} {
			bad := mutate(append([]byte(nil), test.raw...))
			if e := validateTunMRS(context.Background(), test.behavior, tunMRSTestCompress(t, bad)); e == nil {
				t.Fatal("accepted malformed MRS")
			}
		}
		if e := validateTunMRS(context.Background(), test.behavior, data[:len(data)-1]); e == nil {
			t.Fatal("truncated zstd")
		}
		if e := validateTunMRS(context.Background(), "classical", data); e == nil {
			t.Fatal("classical MRS")
		}
	}
	// A forged tiny header declaring enormous arrays must fail before allocation.
	forged := tunMRSTestHeader(0, 1)
	binary.Write(forged, binary.BigEndian, int64(1<<60))
	if e := validateTunMRS(context.Background(), "domain", tunMRSTestCompress(t, forged.Bytes())); e == nil {
		t.Fatal("unbounded length")
	}
}

func TestTunMRSRejectsBrokenTrieAndCompressionBomb(t *testing.T) {
	raw := tunMRSTestDomainRaw([]string{"a.invalid", "b.invalid"})
	leavesWords := int(binary.BigEndian.Uint64(raw[22:30]))
	bitmapLengthOffset := 30 + leavesWords*8
	bitmapWords := int(binary.BigEndian.Uint64(raw[bitmapLengthOffset : bitmapLengthOffset+8]))
	bitmapStart := bitmapLengthOffset + 8
	labelLengthOffset := bitmapStart + bitmapWords*8
	labelsStart := labelLengthOffset + 8
	for _, mutate := range []func([]byte){
		func(b []byte) { binary.BigEndian.PutUint64(b[30:38], binary.BigEndian.Uint64(b[30:38])|1) }, // root terminal
		func(b []byte) {
			binary.BigEndian.PutUint64(b[bitmapStart:bitmapStart+8], binary.BigEndian.Uint64(b[bitmapStart:bitmapStart+8])|1)
		}, // disconnected tree
		func(b []byte) { b[labelsStart] = 0 },        // invalid domain content
		func(b []byte) { b[len(b)-1] = b[len(b)-2] }, // duplicate sibling labels
	} {
		bad := append([]byte(nil), raw...)
		mutate(bad)
		if e := validateTunMRS(context.Background(), "domain", tunMRSTestCompress(t, bad)); e == nil {
			t.Fatal("accepted malformed trie")
		}
	}
	// Highly compressible output tests the streaming +1 sentinel even if the
	// frame carries an advertised content size. This stays entirely in memory.
	bomb := tunMRSTestCompress(t, make([]byte, tunMRSMaxDecoded+1))
	if e := validateTunMRS(context.Background(), "domain", bomb); e == nil {
		t.Fatal("accepted oversized decoded MRS")
	}
}

func TestTunResourceBundleMRSPreservesFormat(t *testing.T) {
	compressed := tunMRSTestCompress(t, tunMRSTestDomainRaw([]string{"example.invalid", ".suffix.invalid"}))
	config := []byte("rule-providers:\n p:\n  type: http\n  behavior: domain\n  format: mrs\n  url: https://example.invalid/rules\nrules: ['RULE-SET,p,DIRECT,no-resolve']\n")
	out, e := prepareTunResourceBundle(context.Background(), config, func(context.Context, string) ([]byte, error) { return compressed, nil })
	if e != nil {
		t.Fatal(e)
	}
	_, res, e := unpackTunResourceBundle(out)
	if e != nil {
		t.Fatal(e)
	}
	if res[0].Format != "mrs" || !bytes.Equal(res[0].Data, compressed) {
		t.Fatal("mrs bytes/format changed")
	}
}
