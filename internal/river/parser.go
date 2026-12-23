package river

import (
	"fmt"
	"sort"
	"strings"

	"github.com/grafana/alloy/syntax/ast"
	"github.com/grafana/alloy/syntax/parser"
)

// Parse parses an Alloy River configuration file.
func Parse(filename string, src []byte) (*ast.File, error) {
	return parser.ParseFile(filename, src)
}

// AccessChain flattens a nested ast.AccessExpr into dotted identifier segments.
// For example, prometheus.remote_write.prod.receiver returns
// ["prometheus", "remote_write", "prod", "receiver"].
func AccessChain(expr ast.Expr) ([]string, bool) {
	var parts []string
	cur := expr
	for {
		switch n := cur.(type) {
		case *ast.AccessExpr:
			parts = append(parts, n.Name.Name)
			cur = n.Value
		case *ast.IdentifierExpr:
			parts = append(parts, n.Ident.Name)
			// reverse
			for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
				parts[i], parts[j] = parts[j], parts[i]
			}
			return parts, true
		default:
			return nil, false
		}
	}
}

// ExtractAccessRefs collects all unique full dotted access chains within node.
func ExtractAccessRefs(node ast.Node) []string {
	return collectAccessRefs(node)
}

type refCollector struct {
	seen map[string]struct{}
	refs []string
}

func (c *refCollector) Visit(n ast.Node) ast.Visitor {
	if n == nil {
		return nil
	}
	if acc, ok := n.(*ast.AccessExpr); ok {
		if chain, ok := AccessChain(acc); ok && len(chain) >= 2 {
			joined := strings.Join(chain, ".")
			if _, exists := c.seen[joined]; !exists {
				c.seen[joined] = struct{}{}
				c.refs = append(c.refs, joined)
			}
			return nil
		}
	}
	return c
}

func collectAccessRefs(node ast.Node) []string {
	c := &refCollector{seen: make(map[string]struct{})}
	ast.Walk(c, node)
	sort.Strings(c.refs)
	return c.refs
}

// BlockKey returns the canonical component key "<block.name>.<label>" or "<block.name>".
func BlockKey(b *ast.BlockStmt) string {
	name := b.GetBlockName()
	if b.Label != "" {
		return name + "." + b.Label
	}
	return name
}

// MatchBlockRef checks if a dotted access ref targets one of the known block keys
// (e.g. "prometheus.remote_write.prod.receiver" matches key "prometheus.remote_write.prod").
func MatchBlockRef(ref string, knownKeys map[string]struct{}) (string, bool) {
	parts := strings.Split(ref, ".")
	for i := len(parts); i >= 1; i-- {
		candidate := strings.Join(parts[:i], ".")
		if _, ok := knownKeys[candidate]; ok {
			return candidate, true
		}
	}
	return "", false
}

// StmtSpan returns the byte range [start, end) covering stmt, any contiguous
// preceding comment group (with no blank line separator and >= prevEnd), and
// any trailing inline comment on the same line as the closing brace.
func StmtSpan(src []byte, file *ast.File, stmt ast.Stmt, prevEnd int) (int, int) {
	start := ast.StartPos(stmt).Offset()
	end := ast.EndPos(stmt).Offset() + 1 // EndPos is inclusive.

	if start < 0 {
		start = 0
	}
	if end > len(src) {
		end = len(src)
	}

	// Extend backward to start of line if only whitespace precedes start.
	lineStart := start
	for lineStart > prevEnd && lineStart > 0 && src[lineStart-1] != '\n' {
		if src[lineStart-1] != ' ' && src[lineStart-1] != '\t' {
			lineStart = start
			break
		}
		lineStart--
	}
	start = lineStart

	// Extend forward to include trailing inline comment / spaces and single newline.
	for end < len(src) && src[end] != '\n' {
		end++
	}
	if end < len(src) && src[end] == '\n' {
		end++
	}

	// Attach immediately preceding contiguous comment group if not separated by a blank line.
	if file != nil {
		for i := len(file.Comments) - 1; i >= 0; i-- {
			cg := file.Comments[i]
			if len(cg) == 0 {
				continue
			}
			cgStart := cg[0].StartPos.Offset()
			cgEnd := ast.EndPos(cg[len(cg)-1]).Offset() + 1
			if cgEnd > start || cgStart < prevEnd {
				continue
			}
			between := string(src[cgEnd:start])
			if !hasBlankLine(between) && strings.TrimSpace(between) == "" {
				// Extend backward to start of comment line.
				cs := cgStart
				for cs > prevEnd && cs > 0 && src[cs-1] != '\n' {
					cs--
				}
				start = cs
			}
		}
	}

	return start, end
}

func hasBlankLine(s string) bool {
	return strings.Count(s, "\n") >= 2
}

// SliceComplementOpaque returns the untouched verbatim byte slices of src outside
// the provided adopted [start, end) intervals. It never re-prints AST nodes.
func SliceComplementOpaque(src []byte, adoptedSpans [][2]int) []string {
	if len(adoptedSpans) == 0 {
		trimmed := trimEdgeNewlines(string(src))
		if trimmed == "" {
			return nil
		}
		return []string{trimmed + "\n"}
	}

	spans := make([][2]int, len(adoptedSpans))
	copy(spans, adoptedSpans)
	sort.Slice(spans, func(i, j int) bool {
		if spans[i][0] != spans[j][0] {
			return spans[i][0] < spans[j][0]
		}
		return spans[i][1] < spans[j][1]
	})

	// Merge overlapping or adjacent spans.
	merged := make([][2]int, 0, len(spans))
	for _, sp := range spans {
		if sp[0] < 0 {
			sp[0] = 0
		}
		if sp[1] > len(src) {
			sp[1] = len(src)
		}
		if sp[0] >= sp[1] {
			continue
		}
		if len(merged) == 0 || sp[0] > merged[len(merged)-1][1] {
			merged = append(merged, sp)
		} else if sp[1] > merged[len(merged)-1][1] {
			merged[len(merged)-1][1] = sp[1]
		}
	}

	var segments []string
	cursor := 0
	for _, sp := range merged {
		if cursor < sp[0] {
			if seg := trimEdgeNewlines(string(src[cursor:sp[0]])); seg != "" {
				segments = append(segments, seg+"\n")
			}
		}
		cursor = sp[1]
	}
	if cursor < len(src) {
		if seg := trimEdgeNewlines(string(src[cursor:])); seg != "" {
			segments = append(segments, seg+"\n")
		}
	}
	return segments
}

func trimEdgeNewlines(s string) string {
	s = strings.TrimLeft(s, "\r\n")
	s = strings.TrimRight(s, " \t\r\n")
	return s
}

func formatParseErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("invalid River syntax: %w", err)
}
