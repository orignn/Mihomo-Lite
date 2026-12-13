//go:build windows

package main

import (
	"fmt"
	"regexp/syntax"
	"strings"

	"github.com/dlclark/regexp2"
)

const (
	tunGroupRegexMaxBytes    = 4096
	tunGroupRegexMaxDepth    = 64
	tunGroupRegexMaxASTNodes = 1024
	tunGroupRegexMaxBranches = uint64(1024)
	tunGroupRegexWorkBudget  = uint64(64 << 20)
	tunGroupRegexMaxNodes    = 4096
	tunGroupRegexMaxGroups   = 256
)

// validateTunGroupRegex accepts only a bounded, finite subset of the native
// regexp2 language. The caller must retain the original text: the syntax tree
// is a safety check, not a replacement matcher or a rewritten core filter.
func validateTunGroupRegex(text string) error {
	_, err := tunGroupRegexBranches(text)
	return err
}

// validateTunGroupRegexBudget bounds worst-case filter work across every group
// and node, including exclude-filter and the core's backtick-separated filters.
// Units are conservative branch paths * (source bytes + 128) * node count.
func validateTunGroupRegexBudget(groups []map[string]any, nodeCount int) error {
	if len(groups) > tunGroupRegexMaxGroups || nodeCount < 0 || nodeCount > tunGroupRegexMaxNodes {
		return fmt.Errorf("TUN group regex input exceeds group or node bounds")
	}
	if nodeCount == 0 {
		nodeCount = 1
	}
	var total uint64
	for index, group := range groups {
		for _, field := range []string{"filter", "exclude-filter"} {
			value, present := group[field]
			if !present {
				continue
			}
			text, ok := value.(string)
			if !ok {
				return fmt.Errorf("TUN group %d %s must be a string", index+1, field)
			}
			branches, err := tunGroupRegexBranches(text)
			if err != nil {
				return fmt.Errorf("TUN group %d %s: %w", index+1, field, err)
			}
			if text == "" {
				continue // Native empty filters are disabled.
			}
			work := branches * uint64(len(text)+128) * uint64(nodeCount)
			if work > tunGroupRegexWorkBudget-total {
				return fmt.Errorf("TUN group regex aggregate work exceeds %d units", tunGroupRegexWorkBudget)
			}
			total += work
		}
	}
	return nil
}

func tunGroupRegexBranches(text string) (uint64, error) {
	if len(text) > tunGroupRegexMaxBytes {
		return 0, fmt.Errorf("TUN group regex exceeds %d bytes", tunGroupRegexMaxBytes)
	}
	var branches uint64
	astNodes := 0
	for _, part := range strings.Split(text, "`") {
		// Count raw alternatives before Go's parser merges duplicate branches.
		// Otherwise (a|a)(a|a)... collapses to a literal but still makes the
		// native backtracking engine explore exponentially many failed paths.
		paths, err := tunGroupRegexRawBranches(part)
		if err != nil {
			return 0, err
		}
		if paths > tunGroupRegexMaxBranches-branches {
			return 0, fmt.Errorf("TUN group regex exceeds %d finite branch paths", tunGroupRegexMaxBranches)
		}
		branches += paths
		tree, err := syntax.Parse(part, syntax.Perl)
		if err != nil {
			// Neither parser errors nor private filter text may enter reports.
			return 0, fmt.Errorf("TUN group regex has unsupported finite syntax")
		}
		if err := tunGroupRegexCheckAST(tree, 1, &astNodes); err != nil {
			return 0, err
		}
		if _, err := regexp2.Compile(part, regexp2.None); err != nil {
			return 0, fmt.Errorf("TUN group regex is not supported by the native matcher")
		}
	}
	return branches, nil
}

func tunGroupRegexCheckAST(tree *syntax.Regexp, depth int, count *int) error {
	*count++
	if depth > tunGroupRegexMaxDepth || *count > tunGroupRegexMaxASTNodes {
		return fmt.Errorf("TUN group regex exceeds finite AST bounds")
	}
	switch tree.Op {
	case syntax.OpNoMatch, syntax.OpEmptyMatch, syntax.OpLiteral,
		syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar,
		syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText,
		syntax.OpWordBoundary, syntax.OpNoWordBoundary, syntax.OpCapture,
		syntax.OpConcat, syntax.OpAlternate:
	default:
		return fmt.Errorf("TUN group regex repetition or extended features are not allowed")
	}
	for _, child := range tree.Sub {
		if err := tunGroupRegexCheckAST(child, depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

type tunGroupRegexBranchFrame struct {
	product uint64
	sum     uint64
}

func tunGroupRegexRawBranches(text string) (uint64, error) {
	frames := []tunGroupRegexBranchFrame{{product: 1}}
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\\':
			if i+1 >= len(text) {
				return 0, fmt.Errorf("TUN group regex has an incomplete escape")
			}
			i++
			if text[i] >= '1' && text[i] <= '9' {
				return 0, fmt.Errorf("TUN group regex numeric references are not allowed")
			}
			if text[i] == 'Q' || text[i] == 'E' {
				return 0, fmt.Errorf("TUN group regex extended quoting is not allowed")
			}
			if (text[i] == 'p' || text[i] == 'P' || text[i] == 'x') && i+1 < len(text) && text[i+1] == '{' {
				end := strings.IndexByte(text[i+2:], '}')
				if end < 0 {
					return 0, fmt.Errorf("TUN group regex has an incomplete escape")
				}
				i += end + 2
			}
		case '[':
			end, err := tunGroupRegexClassEnd(text, i)
			if err != nil {
				return 0, err
			}
			i = end
		case '*', '+', '?':
			return 0, fmt.Errorf("TUN group regex repetition is not allowed")
		case '{':
			if tunGroupRegexRepeatAt(text, i) {
				return 0, fmt.Errorf("TUN group regex repetition is not allowed")
			}
		case '(':
			if len(frames)-1 >= tunGroupRegexMaxDepth {
				return 0, fmt.Errorf("TUN group regex exceeds finite nesting bounds")
			}
			if i+1 < len(text) && text[i+1] == '?' {
				end, flagsOnly, err := tunGroupRegexGroupPrefix(text, i)
				if err != nil {
					return 0, err
				}
				i = end
				if flagsOnly {
					continue
				}
			}
			frames = append(frames, tunGroupRegexBranchFrame{product: 1})
		case '|':
			frame := &frames[len(frames)-1]
			if frame.product >= tunGroupRegexMaxBranches-frame.sum {
				return 0, fmt.Errorf("TUN group regex exceeds %d finite branch paths", tunGroupRegexMaxBranches)
			}
			frame.sum += frame.product
			frame.product = 1
		case ')':
			if len(frames) == 1 {
				return 0, fmt.Errorf("TUN group regex has an unmatched group")
			}
			frame := frames[len(frames)-1]
			if frame.product > tunGroupRegexMaxBranches-frame.sum {
				return 0, fmt.Errorf("TUN group regex exceeds %d finite branch paths", tunGroupRegexMaxBranches)
			}
			paths := frame.sum + frame.product
			frames = frames[:len(frames)-1]
			parent := &frames[len(frames)-1]
			if paths > tunGroupRegexMaxBranches/parent.product {
				return 0, fmt.Errorf("TUN group regex exceeds %d finite branch paths", tunGroupRegexMaxBranches)
			}
			parent.product *= paths
		}
	}
	if len(frames) != 1 {
		return 0, fmt.Errorf("TUN group regex has an unmatched group")
	}
	frame := frames[0]
	if frame.product > tunGroupRegexMaxBranches-frame.sum {
		return 0, fmt.Errorf("TUN group regex exceeds %d finite branch paths", tunGroupRegexMaxBranches)
	}
	return frame.sum + frame.product, nil
}

func tunGroupRegexClassEnd(text string, start int) (int, error) {
	i := start + 1
	if i < len(text) && text[i] == '^' {
		i++
	}
	if i < len(text) && text[i] == ']' {
		i++ // A closing bracket in the first position is a class literal.
	}
	for ; i < len(text); i++ {
		if text[i] == '\\' {
			i++
			continue
		}
		if text[i] == '[' && i+1 < len(text) && text[i+1] == ':' {
			end := strings.Index(text[i+2:], ":]")
			if end < 0 {
				return 0, fmt.Errorf("TUN group regex has an incomplete character class")
			}
			i += end + 3
			continue
		}
		if text[i] == ']' {
			return i, nil
		}
	}
	return 0, fmt.Errorf("TUN group regex has an incomplete character class")
}

func tunGroupRegexGroupPrefix(text string, start int) (int, bool, error) {
	i := start + 2
	// Named captures are finite if both parsers accept them; their names never
	// leave this function, and backreferences are independently forbidden.
	if i < len(text) && text[i] == 'P' {
		i++
	}
	if i < len(text) && text[i] == '<' {
		end := strings.IndexByte(text[i+1:], '>')
		if end >= 0 {
			return i + end + 1, false, nil
		}
	}
	for ; i < len(text); i++ {
		switch text[i] {
		case 'i', 'm', 's', 'U', '-':
			continue
		case ':':
			return i, false, nil
		case ')':
			return i, true, nil
		default:
			return 0, false, fmt.Errorf("TUN group regex extended group features are not allowed")
		}
	}
	return 0, false, fmt.Errorf("TUN group regex has an incomplete group prefix")
}

func tunGroupRegexRepeatAt(text string, start int) bool {
	i := start + 1
	first := i
	for i < len(text) && text[i] >= '0' && text[i] <= '9' {
		i++
	}
	if i == first {
		return false
	}
	if i < len(text) && text[i] == ',' {
		i++
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
		}
	}
	return i < len(text) && text[i] == '}'
}
