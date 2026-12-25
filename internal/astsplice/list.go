package astsplice

import (
	"bytes"
	"fmt"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/kalliora/hclpatch/internal/eval"
	"github.com/zclconf/go-cty/cty"
)

// ListEditor performs lossless, comment-preserving structural edits on an HCL tuple/list expression.
type ListEditor struct {
	src        []byte
	filename   string
	baseIndent string
}

// NewListEditor creates an editor for an HCL tuple/list literal expression.
func NewListEditor(exprSrc []byte, filename string, baseIndent string) (*ListEditor, error) {
	ed := &ListEditor{
		src:        append([]byte(nil), bytes.TrimSpace(exprSrc)...),
		filename:   filename,
		baseIndent: baseIndent,
	}
	if _, err := ed.parse(); err != nil {
		return nil, err
	}
	return ed, nil
}

// Bytes returns the current list expression bytes.
func (e *ListEditor) Bytes() []byte {
	return append([]byte(nil), e.src...)
}

func (e *ListEditor) parse() (*hclsyntax.TupleConsExpr, error) {
	expr, diags := hclsyntax.ParseExpression(e.src, e.filename, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, fmt.Errorf("invalid list expression: %s", diags.Error())
	}
	tup, ok := expr.(*hclsyntax.TupleConsExpr)
	if !ok {
		return nil, fmt.Errorf("expression is not an HCL list/tuple literal (got %s)", eval.ExprKind(expr))
	}
	return tup, nil
}

// Append appends an element to the end of the list. If unique is true, skips if already present.
func (e *ListEditor) Append(elemBytes []byte, unique bool, matchVal cty.Value) (bool, error) {
	tup, err := e.parse()
	if err != nil {
		return false, err
	}
	trimmed := bytes.TrimSpace(elemBytes)
	if unique && e.contains(tup, matchVal, trimmed) {
		return false, nil
	}

	next := e.insertEnd(tup, trimmed)
	if err := e.commit(next); err != nil {
		return false, err
	}
	return true, nil
}

// Prepend inserts an element at the beginning of the list. If unique is true, skips if already present.
func (e *ListEditor) Prepend(elemBytes []byte, unique bool, matchVal cty.Value) (bool, error) {
	tup, err := e.parse()
	if err != nil {
		return false, err
	}
	trimmed := bytes.TrimSpace(elemBytes)
	if unique && e.contains(tup, matchVal, trimmed) {
		return false, nil
	}

	next := e.insertStart(tup, trimmed)
	if err := e.commit(next); err != nil {
		return false, err
	}
	return true, nil
}

// Remove deletes all elements matching matchVal (if known/non-NilVal) or matchExprRaw.
func (e *ListEditor) Remove(matchVal cty.Value, matchExprRaw []byte) (bool, error) {
	tup, err := e.parse()
	if err != nil {
		return false, err
	}

	var indices []int
	for i, elem := range tup.Exprs {
		if e.elemMatches(elem, matchVal, matchExprRaw) {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		return false, nil
	}

	// Remove from back to front so earlier indices remain valid.
	for i := len(indices) - 1; i >= 0; i-- {
		curTup, err := e.parse()
		if err != nil {
			return false, err
		}
		next := e.removeAt(curTup, indices[i])
		if err := e.commit(next); err != nil {
			return false, err
		}
	}
	return true, nil
}

// Replace replaces all matching elements in-place with newBytes.
func (e *ListEditor) Replace(matchVal cty.Value, matchExprRaw []byte, newBytes []byte) (bool, error) {
	tup, err := e.parse()
	if err != nil {
		return false, err
	}
	trimmedNew := bytes.TrimSpace(newBytes)
	changed := false

	// Replace back-to-front so ranges stay valid.
	next := append([]byte(nil), e.src...)
	for i := len(tup.Exprs) - 1; i >= 0; i-- {
		elem := tup.Exprs[i]
		if !e.elemMatches(elem, matchVal, matchExprRaw) {
			continue
		}
		rng := elem.Range()
		cur := bytes.TrimSpace(next[rng.Start.Byte:rng.End.Byte])
		if TokensEqual(cur, trimmedNew) {
			continue
		}
		next = replaceBytes(next, rng.Start.Byte, rng.End.Byte, trimmedNew)
		changed = true
	}
	if !changed {
		return false, nil
	}
	if err := e.commit(next); err != nil {
		return false, err
	}
	return true, nil
}

func (e *ListEditor) contains(tup *hclsyntax.TupleConsExpr, matchVal cty.Value, matchExprRaw []byte) bool {
	for _, elem := range tup.Exprs {
		if e.elemMatches(elem, matchVal, matchExprRaw) {
			return true
		}
	}
	return false
}

func (e *ListEditor) elemMatches(elem hclsyntax.Expression, matchVal cty.Value, matchExprRaw []byte) bool {
	if matchVal != cty.NilVal && matchVal.IsKnown() {
		v, diags := elem.Value(nil)
		if !diags.HasErrors() && v.IsKnown() && v.RawEquals(matchVal) {
			return true
		}
	}
	if len(matchExprRaw) > 0 {
		rng := elem.Range()
		cur := bytes.TrimSpace(e.src[rng.Start.Byte:rng.End.Byte])
		if TokensEqual(cur, bytes.TrimSpace(matchExprRaw)) {
			return true
		}
	}
	return false
}

func (e *ListEditor) commit(next []byte) error {
	expr, diags := hclsyntax.ParseExpression(next, e.filename, hcl.InitialPos)
	if diags.HasErrors() {
		return fmt.Errorf("spliced list expression is invalid HCL: %s\n%s", diags.Error(), string(next))
	}
	if _, ok := expr.(*hclsyntax.TupleConsExpr); !ok {
		return fmt.Errorf("spliced expression is no longer a list literal")
	}
	e.src = next
	return nil
}

func (e *ListEditor) insertEnd(tup *hclsyntax.TupleConsExpr, elem []byte) []byte {
	closeBracket := tup.SrcRange.End.Byte - 1
	isMultiLine := bytes.Contains(e.src, []byte("\n"))

	if len(tup.Exprs) == 0 {
		if isMultiLine || bytes.Contains(elem, []byte("\n")) {
			itemIndent := e.baseIndent + "  "
			var buf bytes.Buffer
			buf.WriteString("[\n")
			buf.WriteString(itemIndent)
			buf.Write(indentMultiline(elem, itemIndent))
			buf.WriteString(",\n")
			buf.WriteString(e.baseIndent)
			buf.WriteString("]")
			return buf.Bytes()
		}
		var buf bytes.Buffer
		buf.WriteByte('[')
		buf.Write(elem)
		buf.WriteByte(']')
		return buf.Bytes()
	}

	last := tup.Exprs[len(tup.Exprs)-1]
	lastEnd := last.Range().End.Byte
	afterLast := e.src[lastEnd:closeBracket]
	hasTrailingComma := bytes.Contains(afterLast, []byte(","))

	if !isMultiLine && !bytes.Contains(elem, []byte("\n")) {
		var ins bytes.Buffer
		if !hasTrailingComma {
			ins.WriteString(", ")
			ins.Write(elem)
			return replaceBytes(e.src, lastEnd, lastEnd, ins.Bytes())
		}
		commaPos := lastEnd + bytes.IndexByte(afterLast, ',') + 1
		ins.WriteString(" ")
		ins.Write(elem)
		return replaceBytes(e.src, commaPos, commaPos, ins.Bytes())
	}

	// Multiline list: ensure previous last item has a comma before appending a new line.
	itemIndent := detectItemIndent(e.src, tup.Exprs[0].Range().Start.Byte, e.baseIndent+"  ")
	indentedElem := indentMultiline(elem, itemIndent)

	work := append([]byte(nil), e.src...)
	if !hasTrailingComma {
		work = replaceBytes(work, lastEnd, lastEnd, []byte(","))
		closeBracket++
	}

	lineStart := lastNewlineBefore(work, closeBracket)
	if lineStart == -1 {
		// Edge case: single-line list receiving a multiline element.
		var ins bytes.Buffer
		ins.WriteString("\n")
		ins.WriteString(itemIndent)
		ins.Write(indentedElem)
		ins.WriteString(",\n")
		ins.WriteString(e.baseIndent)
		return replaceBytes(work, lastEnd+1, closeBracket, ins.Bytes())
	}

	insertPos := lineStart + 1
	var ins bytes.Buffer
	ins.WriteString(itemIndent)
	ins.Write(indentedElem)
	if hasTrailingComma {
		ins.WriteString(",")
	}
	ins.WriteString("\n")
	return replaceBytes(work, insertPos, insertPos, ins.Bytes())
}

func (e *ListEditor) insertStart(tup *hclsyntax.TupleConsExpr, elem []byte) []byte {
	openBracket := tup.SrcRange.Start.Byte
	if len(tup.Exprs) == 0 {
		return e.insertEnd(tup, elem)
	}

	isMultiLine := bytes.Contains(e.src, []byte("\n"))
	if !isMultiLine && !bytes.Contains(elem, []byte("\n")) {
		firstStart := tup.Exprs[0].Range().Start.Byte
		var ins bytes.Buffer
		ins.Write(elem)
		ins.WriteString(", ")
		return replaceBytes(e.src, firstStart, firstStart, ins.Bytes())
	}

	itemIndent := detectItemIndent(e.src, tup.Exprs[0].Range().Start.Byte, e.baseIndent+"  ")
	indentedElem := indentMultiline(elem, itemIndent)
	insertPos := openBracket + 1
	if insertPos < len(e.src) && e.src[insertPos] == '\n' {
		insertPos++
	} else {
		// Insert newline right after '['
		var ins bytes.Buffer
		ins.WriteString("\n")
		ins.WriteString(itemIndent)
		ins.Write(indentedElem)
		ins.WriteString(",\n")
		ins.WriteString(itemIndent)
		return replaceBytes(e.src, openBracket+1, tup.Exprs[0].Range().Start.Byte, ins.Bytes())
	}

	var ins bytes.Buffer
	ins.WriteString(itemIndent)
	ins.Write(indentedElem)
	ins.WriteString(",\n")
	return replaceBytes(e.src, insertPos, insertPos, ins.Bytes())
}

func (e *ListEditor) removeAt(tup *hclsyntax.TupleConsExpr, idx int) []byte {
	elem := tup.Exprs[idx]
	closeBracket := tup.SrcRange.End.Byte - 1
	isMultiLine := bytes.Contains(e.src, []byte("\n"))

	if len(tup.Exprs) == 1 && !hasListCommentsOutside(e.src, elem) {
		return []byte("[]")
	}

	if !isMultiLine {
		start := elem.Range().Start.Byte
		end := elem.Range().End.Byte
		if idx < len(tup.Exprs)-1 {
			nextStart := tup.Exprs[idx+1].Range().Start.Byte
			return replaceBytes(e.src, start, nextStart, nil)
		}
		if idx > 0 {
			prevEnd := tup.Exprs[idx-1].Range().End.Byte
			return replaceBytes(e.src, prevEnd, end, nil)
		}
		return []byte("[]")
	}

	// Multiline: remove from start of element's line through end of element's line.
	lineStart := lastNewlineBefore(e.src, elem.Range().Start.Byte)
	if lineStart == -1 {
		lineStart = 0
	} else {
		lineStart++
	}
	lineEnd := elem.Range().End.Byte
	for lineEnd < closeBracket && e.src[lineEnd] != '\n' {
		lineEnd++
	}
	if lineEnd < closeBracket && e.src[lineEnd] == '\n' {
		lineEnd++
	}
	return replaceBytes(e.src, lineStart, lineEnd, nil)
}

func hasListCommentsOutside(src []byte, elem hclsyntax.Expression) bool {
	before := src[:elem.Range().Start.Byte]
	after := src[elem.Range().End.Byte:]
	return bytes.Contains(before, []byte("#")) || bytes.Contains(before, []byte("//")) ||
		bytes.Contains(before, []byte("/*")) || bytes.Contains(after, []byte("#")) ||
		bytes.Contains(after, []byte("//")) || bytes.Contains(after, []byte("/*"))
}
