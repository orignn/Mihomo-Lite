//go:build windows

package main

import (
	"os"
	"strings"
	"testing"

	"github.com/dlclark/regexp2"
	"gopkg.in/yaml.v3"
)

func TestTunGroupRegexFiniteSelection(t *testing.T) {
	cases := []struct {
		pattern string
		match   string
	}{
		{`^(?:US|美国|🇺🇸)$`, "🇺🇸"},
		{`(?i)^(us|hongkong)$`, "US"},
		{`(?i:us)|香港`, "US"},
		{`^[A-Z][0-9]$`, "A1"},
		{`^[()+*?|{}]$`, "+"},
		{`^\+\?\{\}$`, "+?{}"},
		{`^\p{L}\p{L}$`, "US"},
		{`\A香港\z`, "香港"},
		{`^country {name}$`, "country {name}"},
	}
	for _, tc := range cases {
		t.Run(tc.pattern, func(t *testing.T) {
			if err := validateTunGroupRegex(tc.pattern); err != nil {
				t.Fatalf("finite selection rejected: %v", err)
			}
			re, err := regexp2.Compile(tc.pattern, regexp2.None)
			if err != nil {
				t.Fatal("native compile failed")
			}
			matched, err := re.MatchString(tc.match)
			if err != nil || !matched {
				t.Fatal("native finite selection semantics changed")
			}
		})
	}
	for _, text := range []string{"", "US`HK", "`US`", strings.Repeat("(?:", 64) + "a" + strings.Repeat(")", 64)} {
		if err := validateTunGroupRegex(text); err != nil {
			t.Fatalf("finite split or group rejected: %v", err)
		}
	}
}

func TestTunGroupRegexRejectsBacktrackingFeatures(t *testing.T) {
	patterns := []string{
		`^(a+)+$`, `(a|aa)+`, `a*`, `a+`, `a?`,
		`a{0}`, `a{1}`, `a{2,3}`, `a{1,}`, `a{000001}`,
		`(?=a)`, `(?!a)`, `(?<=a)`, `(?<!a)`, `(?>a)`,
		`(a)\1`, `(a)\123`, `(?<name>a)\k<name>`,
		`(?n)a`, `(?x)a`, `(?'name'a)`, `(?(1)a|b)`,
	}
	for _, pattern := range patterns {
		t.Run(pattern, func(t *testing.T) {
			if err := validateTunGroupRegex(pattern); err == nil {
				t.Fatal("unsafe native pattern accepted")
			}
		})
	}
	if err := validateTunGroupRegex(`(privateMarker+)+$`); err == nil || strings.Contains(err.Error(), "privateMarker") {
		t.Fatal("private regex text must not enter diagnostics")
	}
}

func TestTunGroupRegexRawBranchAndASTBounds(t *testing.T) {
	// regexp/syntax simplifies all duplicate alternatives to one literal.
	// Native regexp2 preserves the raw backtracking paths, so AST-only checks
	// cannot defend against this deliberately finite combinatorial pattern.
	if err := validateTunGroupRegex(strings.Repeat("(a|a)", 10) + "!"); err != nil {
		t.Fatalf("1024 raw paths should fit the per-pattern bound: %v", err)
	}
	for _, text := range []string{
		strings.Repeat("(a|a)", 11) + "!",
		strings.Repeat("(?:a|a)", 11) + "!",
		strings.Repeat("a|", 1024) + "a",
		strings.Repeat("a`", 1024) + "a",
		strings.Repeat("(", 65) + "a" + strings.Repeat(")", 65),
		strings.Repeat("(a)", 513),
		strings.Repeat("a", 4097),
	} {
		if err := validateTunGroupRegex(text); err == nil {
			t.Fatal("finite expression outside raw-path, depth, AST or byte bound accepted")
		}
	}
	for _, text := range []string{strings.Repeat("[|]", 1025), strings.Repeat(`\|`, 1024)} {
		if err := validateTunGroupRegex(text); err != nil {
			t.Fatalf("escaped or class alternatives must remain literal: %v", err)
		}
	}
	if err := validateTunGroupRegex(strings.Repeat("a`", 1023) + "a"); err != nil {
		t.Fatalf("1024 split paths should fit: %v", err)
	}
}

func TestTunGroupRegexAggregateBudget(t *testing.T) {
	groups := make([]map[string]any, 64)
	for i := range groups {
		groups[i] = map[string]any{"filter": strings.Repeat("a", 128)}
	}
	// 64 * one branch * (128 bytes + 128) * 4096 nodes = 64 Mi units.
	if err := validateTunGroupRegexBudget(groups, 4096); err != nil {
		t.Fatalf("exact aggregate boundary should pass: %v", err)
	}
	groups[0]["exclude-filter"] = "a"
	if err := validateTunGroupRegexBudget(groups, 4096); err == nil {
		t.Fatal("exclude-filter must count against the aggregate budget")
	}
	if err := validateTunGroupRegexBudget([]map[string]any{{"filter": strings.Repeat("(a|a)", 10)}}, 4096); err == nil {
		t.Fatal("raw branch work must be multiplied by every possible node")
	}
	for _, test := range []struct {
		groups []map[string]any
		nodes  int
	}{
		{make([]map[string]any, 257), 1},
		{nil, 4097},
		{nil, -1},
		{[]map[string]any{{"filter": true}}, 1},
		{[]map[string]any{{"exclude-filter": `(a+)+$`}}, 1},
	} {
		if err := validateTunGroupRegexBudget(test.groups, test.nodes); err == nil {
			t.Fatal("out-of-bound or mistyped aggregate input accepted")
		}
	}
	if err := validateTunGroupRegexBudget([]map[string]any{{"filter": "", "exclude-filter": "US`HK"}}, 27); err != nil {
		t.Fatalf("ordinary empty and finite filters rejected: %v", err)
	}
}

// Private audit is opt-in, metadata-only and independent of real cores or
// application projection. Parser errors, names and filter values stay private.
func TestTunGroupRegexPrivateFixture(t *testing.T) {
	path := os.Getenv("MIHOMO_TEST_TUN_PROJECTION_PRIVATE")
	if path == "" {
		t.Skip("requires opt-in private fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("private fixture unavailable")
	}
	var doc yaml.Node
	if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		t.Fatal("private fixture invalid")
	}
	root := doc.Content[0]
	var groups []map[string]any
	nodeCount := 0
	for i := 0; i+1 < len(root.Content); i += 2 {
		switch root.Content[i].Value {
		case "proxies":
			if root.Content[i+1].Kind != yaml.SequenceNode {
				t.Fatal("private node list invalid")
			}
			nodeCount = len(root.Content[i+1].Content)
		case "proxy-groups":
			if root.Content[i+1].Decode(&groups) != nil {
				t.Fatal("private group list invalid")
			}
		}
	}
	accepted := 0
	var branchCount uint64
	for _, group := range groups {
		for _, field := range []string{"filter", "exclude-filter"} {
			value, present := group[field]
			if !present {
				continue
			}
			text, ok := value.(string)
			if !ok {
				t.Fatal("private filter type invalid")
			}
			branches, err := tunGroupRegexBranches(text)
			if err != nil {
				t.Fatal("private finite filter rejected")
			}
			accepted++
			branchCount += branches
		}
	}
	if err := validateTunGroupRegexBudget(groups, nodeCount); err != nil {
		t.Fatal("private finite filter aggregate rejected")
	}
	t.Logf("private finite filters accepted: %d patterns, %d branch paths, %d groups, %d nodes", accepted, branchCount, len(groups), nodeCount)
}
