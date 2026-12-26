package hclpatch

import (
	"fmt"
	"strings"
)

type diffOpKind int

const (
	diffEqual diffOpKind = iota
	diffDelete
	diffInsert
)

type diffLine struct {
	kind diffOpKind
	text string
}

// unifiedDiff produces a standard unified diff with 3 lines of context.
func unifiedDiff(orig, patched []byte, filename string) string {
	a := splitLines(string(orig))
	b := splitLines(string(patched))
	ops := computeLineDiff(a, b)

	hasChanges := false
	for _, op := range ops {
		if op.kind != diffEqual {
			hasChanges = true
			break
		}
	}
	if !hasChanges {
		return ""
	}

	const ctxLines = 3
	type hunk struct {
		startA, countA int
		startB, countB int
		lines          []diffLine
	}

	// Build index mapping from ops to 1-based line numbers in A and B.
	aLine := make([]int, len(ops)+1)
	bLine := make([]int, len(ops)+1)
	la, lb := 1, 1
	for i, op := range ops {
		aLine[i] = la
		bLine[i] = lb
		switch op.kind {
		case diffEqual:
			la++
			lb++
		case diffDelete:
			la++
		case diffInsert:
			lb++
		}
	}
	aLine[len(ops)] = la
	bLine[len(ops)] = lb

	// Group changed ops into hunks with ctxLines of surrounding context.
	var hunks []hunk
	i := 0
	for i < len(ops) {
		if ops[i].kind == diffEqual {
			i++
			continue
		}
		start := i - ctxLines
		if start < 0 {
			start = 0
		}
		end := i
		for end < len(ops) {
			if ops[end].kind != diffEqual {
				end++
				continue
			}
			// Check if another change is within 2*ctxLines.
			nextChange := end
			for nextChange < len(ops) && ops[nextChange].kind == diffEqual {
				nextChange++
			}
			if nextChange < len(ops) && nextChange-end <= 2*ctxLines {
				end = nextChange
				continue
			}
			break
		}
		hunkEnd := end + ctxLines
		if hunkEnd > len(ops) {
			hunkEnd = len(ops)
		}

		h := hunk{
			startA: aLine[start],
			startB: bLine[start],
			lines:  ops[start:hunkEnd],
		}
		for _, dl := range h.lines {
			switch dl.kind {
			case diffEqual:
				h.countA++
				h.countB++
			case diffDelete:
				h.countA++
			case diffInsert:
				h.countB++
			}
		}
		hunks = append(hunks, h)
		i = hunkEnd
	}

	var out strings.Builder
	out.WriteString(fmt.Sprintf("--- a/%s\n+++ b/%s\n", filename, filename))
	for _, h := range hunks {
		out.WriteString(fmt.Sprintf("@@ -%d,%d +%d,%d @@\n", h.startA, h.countA, h.startB, h.countB))
		for _, dl := range h.lines {
			switch dl.kind {
			case diffEqual:
				out.WriteString(" ")
			case diffDelete:
				out.WriteString("-")
			case diffInsert:
				out.WriteString("+")
			}
			out.WriteString(dl.text)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// computeLineDiff computes an LCS-based line diff.
func computeLineDiff(a, b []string) []diffLine {
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var ops []diffLine
	i, j := 0, 0
	for i < m && j < n {
		if a[i] == b[j] {
			ops = append(ops, diffLine{kind: diffEqual, text: a[i]})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffLine{kind: diffDelete, text: a[i]})
			i++
		} else {
			ops = append(ops, diffLine{kind: diffInsert, text: b[j]})
			j++
		}
	}
	for i < m {
		ops = append(ops, diffLine{kind: diffDelete, text: a[i]})
		i++
	}
	for j < n {
		ops = append(ops, diffLine{kind: diffInsert, text: b[j]})
		j++
	}
	return ops
}
