package astsplice

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/kalliora/hclpatch/internal/eval"
)

// ObjectEditor performs lossless, comment-preserving structural edits on an HCL object expression.
type ObjectEditor struct {
	src        []byte
	filename   string
	baseIndent string
}

// NewObjectEditor creates an editor for an HCL object literal expression.
// baseIndent is the indentation of the enclosing attribute line (used when formatting new multiline keys).
func NewObjectEditor(exprSrc []byte, filename string, baseIndent string) (*ObjectEditor, error) {
	ed := &ObjectEditor{
		src:        append([]byte(nil), bytes.TrimSpace(exprSrc)...),
		filename:   filename,
		baseIndent: baseIndent,
	}
	if _, err := ed.parse(); err != nil {
		return nil, err
	}
	return ed, nil
}

// Bytes returns the current object expression bytes.
func (e *ObjectEditor) Bytes() []byte {
	return append([]byte(nil), e.src...)
}

func (e *ObjectEditor) parse() (*hclsyntax.ObjectConsExpr, error) {
	expr, diags := hclsyntax.ParseExpression(e.src, e.filename, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, fmt.Errorf("invalid object expression: %s", diags.Error())
	}
	obj, ok := expr.(*hclsyntax.ObjectConsExpr)
	if !ok {
		return nil, fmt.Errorf("expression is not an HCL object literal (got %s)", eval.ExprKind(expr))
	}
	return obj, nil
}

// GetRawValue returns the raw expression bytes of an existing key, if present.
func (e *ObjectEditor) GetRawValue(key string) ([]byte, bool) {
	obj, err := e.parse()
	if err != nil {
		return nil, false
	}
	for _, item := range obj.Items {
		if k, ok := eval.ExtractObjectKey(item.KeyExpr); ok && k == key {
			rng := item.ValueExpr.Range()
			return append([]byte(nil), bytes.TrimSpace(e.src[rng.Start.Byte:rng.End.Byte])...), true
		}
	}
	return nil, false
}

// Set creates or updates a key in the object expression.
// mode must be "upsert" (or ""), "create_only", or "update_only".
func (e *ObjectEditor) Set(key string, valBytes []byte, mode string) (string, bool, error) {
	if mode == "" {
		mode = "upsert"
	}
	obj, err := e.parse()
	if err != nil {
		return "", false, err
	}

	valTrimmed := bytes.TrimSpace(valBytes)

	// Check if key already exists.
	for _, item := range obj.Items {
		if k, ok := eval.ExtractObjectKey(item.KeyExpr); ok && k == key {
			if mode == "create_only" {
				return "", false, nil
			}
			vr := item.ValueExpr.Range()
			cur := bytes.TrimSpace(e.src[vr.Start.Byte:vr.End.Byte])
			if TokensEqual(cur, valTrimmed) {
				return "", false, nil
			}
			next := replaceBytes(e.src, vr.Start.Byte, vr.End.Byte, valTrimmed)
			if err := e.commit(next); err != nil {
				return "", false, err
			}
			return "updated", true, nil
		}
	}

	// Key does not exist.
	if mode == "update_only" {
		return "", false, nil
	}

	formattedKey := FormatObjectKey(key)
	next := e.insertNewItem(obj, formattedKey, valTrimmed)
	if err := e.commit(next); err != nil {
		return "", false, err
	}
	return "created", true, nil
}

// Remove deletes a key from the object expression.
func (e *ObjectEditor) Remove(key string) (bool, error) {
	obj, err := e.parse()
	if err != nil {
		return false, err
	}

	idx := -1
	for i, item := range obj.Items {
		if k, ok := eval.ExtractObjectKey(item.KeyExpr); ok && k == key {
			idx = i
			break
		}
	}
	if idx == -1 {
		return false, nil
	}

	next := e.removeItem(obj, idx)
	if err := e.commit(next); err != nil {
		return false, err
	}
	return true, nil
}

// Rename renames an existing key while preserving its value expression and comments.
func (e *ObjectEditor) Rename(oldKey, newKey string) (bool, error) {
	if oldKey == newKey {
		return false, nil
	}
	obj, err := e.parse()
	if err != nil {
		return false, err
	}

	var target *hclsyntax.ObjectConsItem
	for i := range obj.Items {
		k, ok := eval.ExtractObjectKey(obj.Items[i].KeyExpr)
		if !ok {
			continue
		}
		if k == newKey {
			return false, fmt.Errorf("cannot rename key %q to %q: target key already exists", oldKey, newKey)
		}
		if k == oldKey {
			target = &obj.Items[i]
		}
	}
	if target == nil {
		return false, nil
	}

	kr := target.KeyExpr.Range()
	next := replaceBytes(e.src, kr.Start.Byte, kr.End.Byte, []byte(FormatObjectKey(newKey)))
	if err := e.commit(next); err != nil {
		return false, err
	}
	return true, nil
}

func (e *ObjectEditor) commit(next []byte) error {
	expr, diags := hclsyntax.ParseExpression(next, e.filename, hcl.InitialPos)
	if diags.HasErrors() {
		return fmt.Errorf("spliced object expression is invalid HCL: %s\n%s", diags.Error(), string(next))
	}
	if _, ok := expr.(*hclsyntax.ObjectConsExpr); !ok {
		return fmt.Errorf("spliced expression is no longer an object literal")
	}
	e.src = next
	return nil
}

func (e *ObjectEditor) insertNewItem(obj *hclsyntax.ObjectConsExpr, key string, val []byte) []byte {
	closeBrace := obj.SrcRange.End.Byte - 1
	isMultiLine := bytes.Contains(e.src, []byte("\n"))
	valHasNewline := bytes.Contains(val, []byte("\n"))

	if len(obj.Items) == 0 {
		// Empty object `{}` or `{\n}` -> prefer multiline for clean Terraform readability.
		itemIndent := e.baseIndent + "  "
		indentedVal := indentMultiline(val, itemIndent)
		var buf bytes.Buffer
		buf.WriteString("{\n")
		buf.WriteString(itemIndent)
		buf.WriteString(key)
		buf.WriteString(" = ")
		buf.Write(indentedVal)
		buf.WriteString("\n")
		buf.WriteString(e.baseIndent)
		buf.WriteString("}")
		return buf.Bytes()
	}

	if !isMultiLine && !valHasNewline {
		// Single-line object: `{ A = 1, B = 2 }` -> `{ A = 1, B = 2, C = 3 }`
		last := obj.Items[len(obj.Items)-1]
		afterLast := e.src[last.ValueExpr.Range().End.Byte:closeBrace]
		hasComma := bytes.Contains(afterLast, []byte(","))
		var insert bytes.Buffer
		if !hasComma {
			insert.WriteString(", ")
		} else if !bytes.HasSuffix(afterLast, []byte(" ")) {
			insert.WriteString(" ")
		}
		insert.WriteString(key)
		insert.WriteString(" = ")
		insert.Write(val)

		insertPos := last.ValueExpr.Range().End.Byte
		if hasComma {
			// Insert after the comma (and trailing space if any, before final space before '}').
			commaOff := bytes.IndexByte(afterLast, ',')
			insertPos += commaOff + 1
		}
		return replaceBytes(e.src, insertPos, insertPos, insert.Bytes())
	}

	// Multiline object: detect item indentation from existing items.
	itemIndent := detectItemIndent(e.src, obj.Items[0].KeyExpr.Range().Start.Byte, e.baseIndent+"  ")
	indentedVal := indentMultiline(val, itemIndent)

	// Insert right before the closing brace's line indentation.
	lineStart := lastNewlineBefore(e.src, closeBrace)
	if lineStart == -1 {
		// Single-line object getting a multiline value: expand neatly.
		last := obj.Items[len(obj.Items)-1]
		afterLast := e.src[last.ValueExpr.Range().End.Byte:closeBrace]
		var ins bytes.Buffer
		if !bytes.Contains(afterLast, []byte(",")) {
			ins.WriteString(",")
		}
		ins.WriteString("\n")
		ins.WriteString(itemIndent)
		ins.WriteString(key)
		ins.WriteString(" = ")
		ins.Write(indentedVal)
		ins.WriteString("\n")
		ins.WriteString(e.baseIndent)
		return replaceBytes(e.src, last.ValueExpr.Range().End.Byte, closeBrace, ins.Bytes())
	}

	// Ensure there's a newline after the last item if somehow on same line as `}`.
	insertPos := lineStart + 1
	var ins bytes.Buffer
	ins.WriteString(itemIndent)
	ins.WriteString(key)
	ins.WriteString(" = ")
	ins.Write(indentedVal)
	ins.WriteString("\n")
	return replaceBytes(e.src, insertPos, insertPos, ins.Bytes())
}

func (e *ObjectEditor) removeItem(obj *hclsyntax.ObjectConsExpr, idx int) []byte {
	item := obj.Items[idx]
	closeBrace := obj.SrcRange.End.Byte - 1
	isMultiLine := bytes.Contains(e.src, []byte("\n"))

	if len(obj.Items) == 1 && !hasCommentsOutsideItem(e.src, item) {
		return []byte("{}")
	}

	if !isMultiLine {
		start := item.KeyExpr.Range().Start.Byte
		end := item.ValueExpr.Range().End.Byte
		if idx < len(obj.Items)-1 {
			// Consume comma and spaces up to next key.
			nextStart := obj.Items[idx+1].KeyExpr.Range().Start.Byte
			return replaceBytes(e.src, start, nextStart, nil)
		}
		// Last item: consume preceding comma and spaces back to previous value end.
		if idx > 0 {
			prevEnd := obj.Items[idx-1].ValueExpr.Range().End.Byte
			return replaceBytes(e.src, prevEnd, end, nil)
		}
		return []byte("{}")
	}

	// Multiline: remove from start of key's line through end of value's line (including trailing comma & inline comment).
	lineStart := lastNewlineBefore(e.src, item.KeyExpr.Range().Start.Byte)
	if lineStart == -1 {
		lineStart = 0
	} else {
		lineStart++ // keep previous line's '\n'
	}
	lineEnd := item.ValueExpr.Range().End.Byte
	for lineEnd < closeBrace && e.src[lineEnd] != '\n' {
		lineEnd++
	}
	if lineEnd < closeBrace && e.src[lineEnd] == '\n' {
		lineEnd++
	}
	return replaceBytes(e.src, lineStart, lineEnd, nil)
}

func hasCommentsOutsideItem(src []byte, item hclsyntax.ObjectConsItem) bool {
	before := src[:item.KeyExpr.Range().Start.Byte]
	after := src[item.ValueExpr.Range().End.Byte:]
	return bytes.Contains(before, []byte("#")) || bytes.Contains(before, []byte("//")) ||
		bytes.Contains(before, []byte("/*")) || bytes.Contains(after, []byte("#")) ||
		bytes.Contains(after, []byte("//")) || bytes.Contains(after, []byte("/*"))
}

// FormatObjectKey formats an object key as a bare identifier if valid and non-keyword, or quoted otherwise.
func FormatObjectKey(key string) string {
	if isBareObjectKey(key) {
		return key
	}
	return strconv.Quote(key)
}

func isBareObjectKey(key string) bool {
	if key == "" {
		return false
	}
	switch key {
	case "true", "false", "null":
		return false
	}
	return hclsyntax.ValidIdentifier(key)
}

func detectItemIndent(src []byte, itemStart int, fallback string) string {
	nl := lastNewlineBefore(src, itemStart)
	if nl == -1 {
		return fallback
	}
	prefix := src[nl+1 : itemStart]
	for _, b := range prefix {
		if b != ' ' && b != '\t' {
			return fallback
		}
	}
	if len(prefix) == 0 {
		return fallback
	}
	return string(prefix)
}

func lastNewlineBefore(src []byte, pos int) int {
	if pos > len(src) {
		pos = len(src)
	}
	return bytes.LastIndexByte(src[:pos], '\n')
}

func indentMultiline(val []byte, indent string) []byte {
	if !bytes.Contains(val, []byte("\n")) {
		return val
	}
	lines := strings.Split(strings.ReplaceAll(string(val), "\r\n", "\n"), "\n")
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" {
			lines[i] = indent + lines[i]
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func replaceBytes(src []byte, start, end int, repl []byte) []byte {
	out := make([]byte, 0, len(src)-(end-start)+len(repl))
	out = append(out, src[:start]...)
	out = append(out, repl...)
	out = append(out, src[end:]...)
	return out
}

// TokensEqual compares two HCL expression byte slices for token-level equality,
// ignoring insignificant whitespace differences.
func TokensEqual(a, b []byte) bool {
	ta, da := hclsyntax.LexExpression(a, "", hcl.InitialPos)
	tb, db := hclsyntax.LexExpression(b, "", hcl.InitialPos)
	if da.HasErrors() || db.HasErrors() {
		return bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
	}
	fa := filterSignificantTokens(ta)
	fb := filterSignificantTokens(tb)
	if len(fa) != len(fb) {
		return false
	}
	for i := range fa {
		if fa[i].Type != fb[i].Type || !bytes.Equal(fa[i].Bytes, fb[i].Bytes) {
			return false
		}
	}
	return true
}

func filterSignificantTokens(tokens hclsyntax.Tokens) hclsyntax.Tokens {
	out := make(hclsyntax.Tokens, 0, len(tokens))
	for _, t := range tokens {
		switch t.Type {
		case hclsyntax.TokenNewline, hclsyntax.TokenComment, hclsyntax.TokenEOF:
			continue
		default:
			out = append(out, t)
		}
	}
	return out
}
