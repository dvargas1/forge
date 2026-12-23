package river

import (
	"fmt"
	"strings"
)

type diffOpKind byte

const (
	diffEqual  diffOpKind = ' '
	diffDelete diffOpKind = '-'
	diffInsert diffOpKind = '+'
)

type diffLine struct {
	kind diffOpKind
	text string
}

// UnifiedDiff returns a unified diff with 3 lines of context between oldText and newText.
// Returns an empty string if the texts are identical.
func UnifiedDiff(oldLabel, newLabel, oldText, newText string) string {
	if oldText == newText {
		return ""
	}
	oldLines := splitLines(oldText)
	newLines := splitLines(newText)
	ops := computeLCSDiff(oldLines, newLines)

	const ctxLines = 3
	type hunkRange struct{ start, end int }
	var hunks []hunkRange
	for i, op := range ops {
		if op.kind == diffEqual {
			continue
		}
		s := i - ctxLines
		if s < 0 {
			s = 0
		}
		e := i + ctxLines + 1
		if e > len(ops) {
			e = len(ops)
		}
		if len(hunks) == 0 || s > hunks[len(hunks)-1].end {
			hunks = append(hunks, hunkRange{start: s, end: e})
		} else if e > hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = e
		}
	}
	if len(hunks) == 0 {
		return ""
	}

	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n", oldLabel)
	fmt.Fprintf(&b, "+++ %s\n", newLabel)

	for _, h := range hunks {
		oldStart, oldCount := 1, 0
		newStart, newCount := 1, 0
		for i := 0; i < h.start; i++ {
			if ops[i].kind != diffInsert {
				oldStart++
			}
			if ops[i].kind != diffDelete {
				newStart++
			}
		}
		for i := h.start; i < h.end; i++ {
			if ops[i].kind != diffInsert {
				oldCount++
			}
			if ops[i].kind != diffDelete {
				newCount++
			}
		}
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		for i := h.start; i < h.end; i++ {
			b.WriteByte(byte(ops[i].kind))
			b.WriteString(ops[i].text)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func computeLCSDiff(a, b []string) []diffLine {
	n, m := len(a), len(b)
	// Fast prefix/suffix trim keeps DP compact on large configs.
	prefix := 0
	for prefix < n && prefix < m && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < n-prefix && suffix < m-prefix && a[n-1-suffix] == b[m-1-suffix] {
		suffix++
	}

	midA := a[prefix : n-suffix]
	midB := b[prefix : m-suffix]
	la, lb := len(midA), len(midB)

	ops := make([]diffLine, 0, n+m)
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffLine{kind: diffEqual, text: a[i]})
	}

	dp := make([][]int, la+1)
	for i := range dp {
		dp[i] = make([]int, lb+1)
	}
	for i := la - 1; i >= 0; i-- {
		for j := lb - 1; j >= 0; j-- {
			if midA[i] == midB[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	i, j := 0, 0
	for i < la && j < lb {
		if midA[i] == midB[j] {
			ops = append(ops, diffLine{kind: diffEqual, text: midA[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffLine{kind: diffDelete, text: midA[i]})
			i++
		} else {
			ops = append(ops, diffLine{kind: diffInsert, text: midB[j]})
			j++
		}
	}
	for i < la {
		ops = append(ops, diffLine{kind: diffDelete, text: midA[i]})
		i++
	}
	for j < lb {
		ops = append(ops, diffLine{kind: diffInsert, text: midB[j]})
		j++
	}

	for k := 0; k < suffix; k++ {
		ops = append(ops, diffLine{kind: diffEqual, text: a[n-suffix+k]})
	}
	return ops
}
