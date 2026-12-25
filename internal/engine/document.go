package engine

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
)

// Change records a single applied mutation for auditing.
type Change struct {
	Op       string
	Path     string
	Action   string // "created", "updated", "deleted", "renamed"
	Location hcl.Range
}

// Document wraps a target HCL file with a canonical hclwrite CST and a lazily-synced
// hclsyntax AST for semantic inspection and surgical byte-range splicing.
type Document struct {
	filename string
	origSrc  []byte
	wfile    *hclwrite.File

	dirty   bool
	synBody *hclsyntax.Body
	synSrc  []byte

	changes []Change
}

// NewDocument parses target HCL bytes into a mutable Document.
func NewDocument(src []byte, filename string) (*Document, hcl.Diagnostics) {
	// Validate target syntax upfront with hclsyntax.
	synFile, sDiags := hclsyntax.ParseConfig(src, filename, hcl.InitialPos)
	if sDiags.HasErrors() {
		return nil, sDiags
	}
	synBody, ok := synFile.Body.(*hclsyntax.Body)
	if !ok {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Unsupported target HCL syntax",
			Detail:   "Target content must be valid native HCL syntax.",
		}}
	}

	wfile, wDiags := hclwrite.ParseConfig(src, filename, hcl.InitialPos)
	if wDiags.HasErrors() {
		return nil, wDiags
	}

	cp := append([]byte(nil), src...)
	return &Document{
		filename: filename,
		origSrc:  cp,
		wfile:    wfile,
		dirty:    false,
		synBody:  synBody,
		synSrc:   cp,
	}, nil
}

// Filename returns the target filename.
func (d *Document) Filename() string {
	return d.filename
}

// Bytes returns the current HCL content bytes.
func (d *Document) Bytes() []byte {
	return d.wfile.Bytes()
}

// Changed reports whether the output bytes differ from the original input bytes.
func (d *Document) Changed() bool {
	return !bytes.Equal(d.origSrc, d.Bytes())
}

// Changes returns the audit log of applied mutations.
func (d *Document) Changes() []Change {
	return append([]Change(nil), d.changes...)
}

// RecordChange appends a change entry to the audit log.
func (d *Document) RecordChange(ch Change) {
	d.changes = append(d.changes, ch)
}

// MarkDirty invalidates the cached hclsyntax AST after an hclwrite mutation.
func (d *Document) MarkDirty() {
	d.dirty = true
}

// Syntax returns an up-to-date *hclsyntax.Body and its backing source bytes.
func (d *Document) Syntax() (*hclsyntax.Body, []byte, error) {
	if !d.dirty && d.synBody != nil {
		return d.synBody, d.synSrc, nil
	}
	src := d.wfile.Bytes()
	file, diags := hclsyntax.ParseConfig(src, d.filename, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, nil, fmt.Errorf("internal error: target HCL became invalid: %s", diags.Error())
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return nil, nil, fmt.Errorf("internal error: unexpected HCL body type")
	}
	d.synBody = body
	d.synSrc = src
	d.dirty = false
	return d.synBody, d.synSrc, nil
}

// ReplaceBytes replaces [start:end] in the current document bytes and re-parses hclwrite.
func (d *Document) ReplaceBytes(start, end int, repl []byte) error {
	_, src, err := d.Syntax()
	if err != nil {
		return err
	}
	if start < 0 || end > len(src) || start > end {
		return fmt.Errorf("internal splice error: invalid byte range [%d:%d] for len %d", start, end, len(src))
	}
	next := make([]byte, 0, len(src)-(end-start)+len(repl))
	next = append(next, src[:start]...)
	next = append(next, repl...)
	next = append(next, src[end:]...)

	wfile, diags := hclwrite.ParseConfig(next, d.filename, hcl.InitialPos)
	if diags.HasErrors() {
		return fmt.Errorf("mutation produced invalid HCL: %s", diags.Error())
	}
	d.wfile = wfile
	d.dirty = true
	return nil
}

// ResolveBody resolves a block index path (empty slice = root) to both the hclwrite.Body
// and hclsyntax.Body (plus the enclosing *hclsyntax.Block and *hclwrite.Block if non-root).
func (d *Document) ResolveBody(path []int) (
	wbody *hclwrite.Body,
	wblk *hclwrite.Block,
	sbody *hclsyntax.Body,
	sblk *hclsyntax.Block,
	src []byte,
	err error,
) {
	sbody, src, err = d.Syntax()
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	wbody = d.wfile.Body()
	for _, idx := range path {
		wblocks := wbody.Blocks()
		if idx < 0 || idx >= len(wblocks) || idx >= len(sbody.Blocks) {
			return nil, nil, nil, nil, nil, fmt.Errorf("block path index %d out of range", idx)
		}
		wblk = wblocks[idx]
		wbody = wblk.Body()
		sblk = sbody.Blocks[idx]
		sbody = sblk.Body
	}
	return wbody, wblk, sbody, sblk, src, nil
}

// FormatPath builds a human-readable dot path for a block path (for Change audit logs).
func (d *Document) FormatPath(path []int, suffix string) string {
	sbody, _, err := d.Syntax()
	if err != nil {
		return suffix
	}
	var parts []string
	cur := sbody
	for _, idx := range path {
		if idx < 0 || idx >= len(cur.Blocks) {
			break
		}
		blk := cur.Blocks[idx]
		p := blk.Type
		if len(blk.Labels) > 0 {
			p += "." + strings.Join(blk.Labels, ".")
		}
		parts = append(parts, p)
		cur = blk.Body
	}
	if suffix != "" {
		parts = append(parts, suffix)
	}
	return strings.Join(parts, ".")
}

// LineIndentAt returns the leading spaces/tabs of the line containing bytePos in src.
func LineIndentAt(src []byte, bytePos int) string {
	if bytePos > len(src) {
		bytePos = len(src)
	}
	nl := bytes.LastIndexByte(src[:bytePos], '\n')
	lineStart := nl + 1
	end := lineStart
	for end < len(src) && (src[end] == ' ' || src[end] == '\t') {
		end++
	}
	return string(src[lineStart:end])
}

// FormatStrict runs full hclwrite.Format on the document.
func (d *Document) FormatStrict() {
	formatted := hclwrite.Format(d.wfile.Bytes())
	if wfile, diags := hclwrite.ParseConfig(formatted, d.filename, hcl.InitialPos); !diags.HasErrors() {
		d.wfile = wfile
		d.dirty = true
	}
}

// ValidateOutput verifies the final bytes parse cleanly with hclsyntax.
func (d *Document) ValidateOutput() hcl.Diagnostics {
	_, diags := hclsyntax.ParseConfig(d.Bytes(), d.filename, hcl.InitialPos)
	return diags
}
