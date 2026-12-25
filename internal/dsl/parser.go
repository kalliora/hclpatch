package dsl

import (
	"fmt"
	"sort"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// KnownTopLevelBlockTypes lists all block types recognized at the root of an hclpatch body.
var KnownTopLevelBlockTypes = []string{
	"patch",
	"param",
	"locals",
	"assert",
	"select",
	"set",
	"remove",
	"rename",
	"patch_object",
	"patch_list",
	"add_block",
	"ensure_block",
	"remove_block",
	"rename_block",
	"replace_ref",
}

var topLevelBlockSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(KnownTopLevelBlockTypes))
	for _, t := range KnownTopLevelBlockTypes {
		m[t] = struct{}{}
	}
	return m
}()

// BodySchema returns an hcl.BodySchema listing the block types recognized by hclpatch.
// Note that hclpatch supports variable-arity labels on selector and operation blocks;
// when embedding inline alongside host blocks, prefer ParsePartialBody or gohcl's `hcl:",remain"`.
func BodySchema() *hcl.BodySchema {
	blocks := make([]hcl.BlockHeaderSchema, 0, len(KnownTopLevelBlockTypes))
	for _, t := range KnownTopLevelBlockTypes {
		var labels []string
		switch t {
		case "param":
			labels = []string{"name"}
		}
		blocks = append(blocks, hcl.BlockHeaderSchema{
			Type:       t,
			LabelNames: labels,
		})
	}
	return &hcl.BodySchema{Blocks: blocks}
}

// BlockHeaderSchema returns an hcl.BlockHeaderSchema for embedding an hclpatch
// block (e.g. `patch "name" { ... }`) inside a parent HCL schema.
func BlockHeaderSchema(blockType string, labelNames ...string) hcl.BlockHeaderSchema {
	return hcl.BlockHeaderSchema{
		Type:       blockType,
		LabelNames: labelNames,
	}
}

// Parse parses a standalone hclpatch HCL file from bytes.
func Parse(src []byte, filename string) (*Document, hcl.Diagnostics) {
	file, diags := hclsyntax.ParseConfig(src, filename, hcl.InitialPos)
	if diags.HasErrors() {
		return nil, diags
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unsupported HCL body",
			Detail:   "Expected native HCL syntax body.",
		})
		return nil, diags
	}
	doc, parseDiags := parseRootBody(body, src, filename, false)
	diags = append(diags, parseDiags...)
	if diags.HasErrors() {
		return nil, diags
	}
	return doc, diags
}

// ParseBody parses an embedded hcl.Body (strict: rejects unknown attributes/blocks).
func ParseBody(body hcl.Body, src []byte, filename string) (*Document, hcl.Diagnostics) {
	synBody, ok := unwrapSyntaxBody(body)
	if !ok {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Unsupported HCL body",
			Detail:   "hclpatch requires a native HCL syntax body (parsed via hclsyntax or hclparse).",
			Subject:  body.MissingItemRange().Ptr(),
		}}
	}
	return parseRootBody(synBody, src, filename, false)
}

// ParsePartialBody extracts hclpatch blocks from an embedded hcl.Body and returns
// the remaining unconsumed attributes and blocks as an hcl.Body.
func ParsePartialBody(body hcl.Body, src []byte, filename string) (*Document, hcl.Body, hcl.Diagnostics) {
	synBody, ok := unwrapSyntaxBody(body)
	if !ok {
		return nil, body, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Unsupported HCL body",
			Detail:   "hclpatch requires a native HCL syntax body (parsed via hclsyntax or hclparse).",
			Subject:  body.MissingItemRange().Ptr(),
		}}
	}
	doc, diags := parseRootBody(synBody, src, filename, true)
	if diags.HasErrors() {
		return nil, body, diags
	}
	remain := &remainingBody{
		inner:          body,
		consumedBlocks: topLevelBlockSet,
	}
	return doc, remain, diags
}

func unwrapSyntaxBody(body hcl.Body) (*hclsyntax.Body, bool) {
	if sb, ok := body.(*hclsyntax.Body); ok {
		return sb, true
	}
	if rb, ok := body.(*remainingBody); ok {
		return unwrapSyntaxBody(rb.inner)
	}
	return nil, false
}

// remainingBody wraps an hcl.Body, hiding blocks already consumed by ParsePartialBody.
type remainingBody struct {
	inner          hcl.Body
	consumedBlocks map[string]struct{}
}

func (r *remainingBody) Content(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Diagnostics) {
	filtered := r.filterSchema(schema)
	content, remain, diags := r.inner.PartialContent(filtered)
	// Check if anything other than consumedBlocks remains.
	if sb, ok := unwrapSyntaxBody(remain); ok {
		// Check remaining visible attributes and blocks via PartialContent probe.
		emptyContent, _, _ := remain.PartialContent(&hcl.BodySchema{})
		_ = emptyContent
		for name, attr := range sb.Attributes {
			if isAttrVisible(remain, name) {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Unsupported argument",
					Detail:   fmt.Sprintf("An argument named %q is not expected here.", name),
					Subject:  &attr.NameRange,
				})
			}
		}
		for _, blk := range sb.Blocks {
			if _, consumed := r.consumedBlocks[blk.Type]; consumed {
				continue
			}
			if isBlockTypeVisible(remain, blk.Type, len(blk.Labels)) {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Unsupported block type",
					Detail:   fmt.Sprintf("Blocks of type %q are not expected here.", blk.Type),
					Subject:  &blk.TypeRange,
				})
			}
		}
	}
	return content, diags
}

func (r *remainingBody) PartialContent(schema *hcl.BodySchema) (*hcl.BodyContent, hcl.Body, hcl.Diagnostics) {
	filtered := r.filterSchema(schema)
	content, remain, diags := r.inner.PartialContent(filtered)
	return content, &remainingBody{inner: remain, consumedBlocks: r.consumedBlocks}, diags
}

func (r *remainingBody) JustAttributes() (hcl.Attributes, hcl.Diagnostics) {
	return r.inner.JustAttributes()
}

func (r *remainingBody) MissingItemRange() hcl.Range {
	return r.inner.MissingItemRange()
}

func (r *remainingBody) filterSchema(schema *hcl.BodySchema) *hcl.BodySchema {
	out := &hcl.BodySchema{Attributes: schema.Attributes}
	for _, b := range schema.Blocks {
		if _, consumed := r.consumedBlocks[b.Type]; consumed {
			continue
		}
		out.Blocks = append(out.Blocks, b)
	}
	return out
}

// isAttrVisible checks whether an attribute in an hclsyntax.Body has not been hidden by a parent PartialContent.
func isAttrVisible(body hcl.Body, name string) bool {
	content, _, _ := body.PartialContent(&hcl.BodySchema{
		Attributes: []hcl.AttributeSchema{{Name: name}},
	})
	_, ok := content.Attributes[name]
	return ok
}

// isBlockTypeVisible checks whether blocks of a given type are still visible (not hidden by a parent PartialContent).
func isBlockTypeVisible(body hcl.Body, blockType string, labelCount int) bool {
	labels := make([]string, labelCount)
	content, _, _ := body.PartialContent(&hcl.BodySchema{
		Blocks: []hcl.BlockHeaderSchema{{Type: blockType, LabelNames: labels}},
	})
	return len(content.Blocks) > 0
}

// visibleBlocks returns blocks from synBody that haven't been hidden by an outer PartialContent.
func visibleBlocks(synBody *hclsyntax.Body) []*hclsyntax.Block {
	// Fast path: check visibility once per block type using a probe.
	checked := make(map[string]bool)
	var out []*hclsyntax.Block
	for _, blk := range synBody.Blocks {
		vis, seen := checked[blk.Type]
		if !seen {
			vis = isBlockTypeVisible(synBody, blk.Type, len(blk.Labels))
			checked[blk.Type] = vis
		}
		if vis {
			out = append(out, blk)
		}
	}
	return out
}

func parseRootBody(body *hclsyntax.Body, src []byte, filename string, partial bool) (*Document, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	doc := &Document{
		Filename: filename,
		Src:      src,
	}

	if !partial {
		// Reject any visible root-level attributes.
		for _, name := range sortedAttrNames(body.Attributes) {
			if !isAttrVisible(body, name) {
				continue
			}
			attr := body.Attributes[name]
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unsupported root argument",
				Detail:   fmt.Sprintf("Root-level argument %q is not expected in an hclpatch document. Use a `set` block to set root attributes.", name),
				Subject:  &attr.NameRange,
			})
		}
	}

	seenMeta := false
	seenParams := make(map[string]hcl.Range)
	seenLocals := make(map[string]hcl.Range)

	for _, blk := range visibleBlocks(body) {
		switch blk.Type {
		case "patch":
			if seenMeta {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Duplicate patch block",
					Detail:   "Only one `patch` metadata block is allowed per document.",
					Subject:  &blk.TypeRange,
				})
				continue
			}
			seenMeta = true
			meta, mDiags := parseMetaBlock(blk)
			diags = append(diags, mDiags...)
			doc.Meta = meta

		case "param":
			p, pDiags := parseParamBlock(blk)
			diags = append(diags, pDiags...)
			if p != nil {
				if prev, dup := seenParams[p.Name]; dup {
					diags = append(diags, &hcl.Diagnostic{
						Severity: hcl.DiagError,
						Summary:  "Duplicate param declaration",
						Detail:   fmt.Sprintf("Parameter %q was already declared at %s.", p.Name, prev),
						Subject:  &blk.LabelRanges[0],
					})
					continue
				}
				seenParams[p.Name] = blk.DefRange()
				doc.Params = append(doc.Params, p)
			}

		case "locals":
			ls, lDiags := parseLocalsBlock(blk, seenLocals)
			diags = append(diags, lDiags...)
			doc.Locals = append(doc.Locals, ls...)

		default:
			if _, ok := topLevelBlockSet[blk.Type]; !ok {
				if partial {
					continue
				}
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Unsupported block type",
					Detail:   fmt.Sprintf("Block type %q is not valid in an hclpatch document.", blk.Type),
					Subject:  &blk.TypeRange,
				})
				continue
			}
			op, opDiags := parseOpBlock(blk)
			diags = append(diags, opDiags...)
			if op != nil {
				doc.Ops = append(doc.Ops, op)
			}
		}
	}

	return doc, diags
}

func parseMetaBlock(blk *hclsyntax.Block) (Meta, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	meta := Meta{Range: blk.DefRange()}
	if len(blk.Labels) != 0 {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unexpected label on patch block",
			Detail:   "The `patch` metadata block does not take labels.",
			Subject:  &blk.LabelRanges[0],
		})
	}
	diags = append(diags, checkAllowedAttrs(blk.Body, "patch", "name", "description", "version", "format")...)
	diags = append(diags, checkNoBlocks(blk.Body, "patch")...)

	if attr, ok := blk.Body.Attributes["name"]; ok {
		val, d := attr.Expr.Value(nil)
		diags = append(diags, d...)
		if !d.HasErrors() && val.Type() == cty.String {
			meta.Name = val.AsString()
		} else if !d.HasErrors() {
			diags = append(diags, typeErr(attr.Expr.Range(), "name", "string"))
		}
	}
	if attr, ok := blk.Body.Attributes["description"]; ok {
		val, d := attr.Expr.Value(nil)
		diags = append(diags, d...)
		if !d.HasErrors() && val.Type() == cty.String {
			meta.Description = val.AsString()
		} else if !d.HasErrors() {
			diags = append(diags, typeErr(attr.Expr.Range(), "description", "string"))
		}
	}
	if attr, ok := blk.Body.Attributes["version"]; ok {
		val, d := attr.Expr.Value(nil)
		diags = append(diags, d...)
		if !d.HasErrors() && val.Type() == cty.String {
			meta.Version = val.AsString()
		} else if !d.HasErrors() {
			diags = append(diags, typeErr(attr.Expr.Range(), "version", "string"))
		}
	}
	if attr, ok := blk.Body.Attributes["format"]; ok {
		val, d := attr.Expr.Value(nil)
		diags = append(diags, d...)
		if !d.HasErrors() && val.Type() == cty.Bool {
			b := val.True()
			meta.Format = &b
		} else if !d.HasErrors() {
			diags = append(diags, typeErr(attr.Expr.Range(), "format", "bool"))
		}
	}
	return meta, diags
}

func parseParamBlock(blk *hclsyntax.Block) (*Param, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	if len(blk.Labels) != 1 {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Invalid param block labels",
			Detail:   "A `param` block requires exactly 1 label (the parameter name).",
			Subject:  &blk.TypeRange,
		})
		return nil, diags
	}
	p := &Param{
		Name:  blk.Labels[0],
		Type:  cty.DynamicPseudoType,
		Range: blk.DefRange(),
	}

	diags = append(diags, checkAllowedAttrs(blk.Body, "param", "type", "description", "default")...)

	if attr, ok := blk.Body.Attributes["description"]; ok {
		val, d := attr.Expr.Value(nil)
		diags = append(diags, d...)
		if !d.HasErrors() && val.Type() == cty.String {
			p.Description = val.AsString()
		} else if !d.HasErrors() {
			diags = append(diags, typeErr(attr.Expr.Range(), "description", "string"))
		}
	}

	if attr, ok := blk.Body.Attributes["type"]; ok {
		ty, d := typeexpr.TypeConstraint(attr.Expr)
		diags = append(diags, d...)
		if !d.HasErrors() {
			p.Type = ty
			p.TypeRange = attr.Expr.Range()
			p.HasType = true
		}
	}

	if attr, ok := blk.Body.Attributes["default"]; ok {
		p.Default = attr.Expr
	}

	for _, child := range blk.Body.Blocks {
		if child.Type != "validation" {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unsupported block type in param",
				Detail:   fmt.Sprintf("Block type %q is not expected inside `param`; only `validation` is allowed.", child.Type),
				Subject:  &child.TypeRange,
			})
			continue
		}
		if len(child.Labels) != 0 {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unexpected label on validation block",
				Detail:   "`validation` blocks do not take labels.",
				Subject:  &child.LabelRanges[0],
			})
		}
		diags = append(diags, checkAllowedAttrs(child.Body, "validation", "condition", "error_message")...)
		diags = append(diags, checkNoBlocks(child.Body, "validation")...)

		v := &Validation{Range: child.DefRange()}
		if c, ok := child.Body.Attributes["condition"]; ok {
			v.Condition = c.Expr
		} else {
			diags = append(diags, missingAttr(child.DefRange(), "validation", "condition"))
		}
		if m, ok := child.Body.Attributes["error_message"]; ok {
			v.ErrorMessage = m.Expr
		} else {
			diags = append(diags, missingAttr(child.DefRange(), "validation", "error_message"))
		}
		p.Validations = append(p.Validations, v)
	}

	return p, diags
}

func parseLocalsBlock(blk *hclsyntax.Block, seen map[string]hcl.Range) ([]*Local, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	if len(blk.Labels) != 0 {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unexpected label on locals block",
			Detail:   "`locals` blocks do not take labels.",
			Subject:  &blk.LabelRanges[0],
		})
	}
	diags = append(diags, checkNoBlocks(blk.Body, "locals")...)
	var out []*Local
	for _, name := range sortedAttrNames(blk.Body.Attributes) {
		attr := blk.Body.Attributes[name]
		if prev, dup := seen[name]; dup {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Duplicate local value",
				Detail:   fmt.Sprintf("Local %q was already defined at %s.", name, prev),
				Subject:  &attr.NameRange,
			})
			continue
		}
		seen[name] = attr.Range()
		out = append(out, &Local{
			Name:  name,
			Expr:  attr.Expr,
			Range: attr.Range(),
		})
	}
	return out, diags
}

func parseOpBlock(blk *hclsyntax.Block) (Op, hcl.Diagnostics) {
	switch blk.Type {
	case "select":
		return parseSelectOp(blk)
	case "set":
		return parseSetOp(blk)
	case "remove":
		return parseRemoveOp(blk)
	case "rename":
		return parseRenameOp(blk)
	case "patch_object":
		return parsePatchObjectOp(blk)
	case "patch_list":
		return parsePatchListOp(blk)
	case "add_block":
		return parseAddBlockOp(blk)
	case "ensure_block":
		return parseEnsureBlockOp(blk)
	case "remove_block":
		return parseRemoveBlockOp(blk)
	case "rename_block":
		return parseRenameBlockOp(blk)
	case "replace_ref":
		return parseReplaceRefOp(blk)
	case "assert":
		return parseAssertOp(blk)
	default:
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Unsupported operation block",
			Detail:   fmt.Sprintf("Block type %q is not a valid hclpatch operation.", blk.Type),
			Subject:  &blk.TypeRange,
		}}
	}
}

func parseBlockSelector(blk *hclsyntax.Block) (BlockSelector, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	var sel BlockSelector

	typeAttr, hasTypeAttr := blk.Body.Attributes["type"]
	labelsAttr, hasLabelsAttr := blk.Body.Attributes["labels"]

	switch len(blk.Labels) {
	case 0:
		if !hasTypeAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Missing block type selector",
				Detail:   fmt.Sprintf("`%s` without header labels requires a `type` attribute.", blk.Type),
				Subject:  &blk.TypeRange,
			})
		} else {
			sel.DynamicType = typeAttr.Expr
		}
		if hasLabelsAttr {
			sel.DynamicLabels = labelsAttr.Expr
		}
	case 1:
		if hasTypeAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Conflicting block type selector",
				Detail:   fmt.Sprintf("Cannot specify both a header label (%q) and a `type` attribute on `%s`.", blk.Labels[0], blk.Type),
				Subject:  &typeAttr.NameRange,
			})
		}
		sel.StaticType = blk.Labels[0]
		sel.HasStatic = true
		if hasLabelsAttr {
			sel.DynamicLabels = labelsAttr.Expr
		}
	default:
		if hasTypeAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Conflicting block type selector",
				Detail:   fmt.Sprintf("Cannot specify a `type` attribute when header labels are provided on `%s`.", blk.Type),
				Subject:  &typeAttr.NameRange,
			})
		}
		if hasLabelsAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Conflicting block labels selector",
				Detail:   fmt.Sprintf("Cannot specify a `labels` attribute when multiple header labels are provided on `%s`.", blk.Type),
				Subject:  &labelsAttr.NameRange,
			})
		}
		sel.StaticType = blk.Labels[0]
		sel.StaticLabels = append([]string(nil), blk.Labels[1:]...)
		sel.HasStatic = true
	}

	return sel, diags
}

func parseAttrName(blk *hclsyntax.Block) (string, hcl.Expression, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	nameAttr, hasNameAttr := blk.Body.Attributes["name"]
	switch len(blk.Labels) {
	case 0:
		if !hasNameAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Missing attribute name",
				Detail:   fmt.Sprintf("`%s` requires either a block label or a `name` attribute.", blk.Type),
				Subject:  &blk.TypeRange,
			})
			return "", nil, diags
		}
		return "", nameAttr.Expr, diags
	case 1:
		if hasNameAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Conflicting attribute name",
				Detail:   fmt.Sprintf("Cannot specify both label %q and a `name` attribute on `%s`.", blk.Labels[0], blk.Type),
				Subject:  &nameAttr.NameRange,
			})
		}
		return blk.Labels[0], nil, diags
	default:
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Too many labels",
			Detail:   fmt.Sprintf("`%s` accepts at most 1 label (the attribute name).", blk.Type),
			Subject:  &blk.LabelRanges[1],
		})
		return "", nil, diags
	}
}

func parseExpectBlock(blk *hclsyntax.Block) (*Expect, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	if len(blk.Labels) != 0 {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unexpected label on expect block",
			Detail:   "`expect` blocks do not take labels.",
			Subject:  &blk.LabelRanges[0],
		})
	}
	diags = append(diags, checkAllowedAttrs(blk.Body, "expect", "min", "max", "exact")...)
	diags = append(diags, checkNoBlocks(blk.Body, "expect")...)
	exp := &Expect{Range: blk.DefRange()}
	if a, ok := blk.Body.Attributes["min"]; ok {
		exp.Min = a.Expr
	}
	if a, ok := blk.Body.Attributes["max"]; ok {
		exp.Max = a.Expr
	}
	if a, ok := blk.Body.Attributes["exact"]; ok {
		exp.Exact = a.Expr
	}
	if exp.Min == nil && exp.Max == nil && exp.Exact == nil {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Empty expect block",
			Detail:   "`expect` must specify at least one of `min`, `max`, or `exact`.",
			Subject:  &blk.TypeRange,
		})
	}
	if exp.Exact != nil && (exp.Min != nil || exp.Max != nil) {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Conflicting expect constraints",
			Detail:   "`exact` cannot be combined with `min` or `max`.",
			Subject:  &blk.TypeRange,
		})
	}
	return exp, diags
}

func parseSelectOp(blk *hclsyntax.Block) (*SelectOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	sel, sDiags := parseBlockSelector(blk)
	diags = append(diags, sDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "select", "type", "labels", "where", "when", "for_each")...)

	op := &SelectOp{
		Selector: sel,
		Where:    attrExpr(blk.Body, "where"),
		When:     attrExpr(blk.Body, "when"),
		ForEach:  attrExpr(blk.Body, "for_each"),
		Range:    blk.DefRange(),
	}

	for _, child := range blk.Body.Blocks {
		if child.Type == "expect" {
			if op.Expect != nil {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Duplicate expect block",
					Detail:   "Only one `expect` block is allowed per `select`.",
					Subject:  &child.TypeRange,
				})
				continue
			}
			exp, eDiags := parseExpectBlock(child)
			diags = append(diags, eDiags...)
			op.Expect = exp
			continue
		}
		nested, nDiags := parseOpBlock(child)
		diags = append(diags, nDiags...)
		if nested != nil {
			op.Ops = append(op.Ops, nested)
		}
	}
	return op, diags
}

func parseSetOp(blk *hclsyntax.Block) (*SetOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	staticName, dynName, nDiags := parseAttrName(blk)
	diags = append(diags, nDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "set", "name", "value", "expr", "mode", "comment", "when", "for_each")...)
	diags = append(diags, checkNoBlocks(blk.Body, "set")...)

	op := &SetOp{
		StaticName:  staticName,
		DynamicName: dynName,
		Value:       attrExpr(blk.Body, "value"),
		Expr:        attrExpr(blk.Body, "expr"),
		Mode:        attrExpr(blk.Body, "mode"),
		Comment:     attrExpr(blk.Body, "comment"),
		When:        attrExpr(blk.Body, "when"),
		ForEach:     attrExpr(blk.Body, "for_each"),
		Range:       blk.DefRange(),
	}
	diags = append(diags, checkValueOrExpr(blk.DefRange(), "set", op.Value, op.Expr)...)
	return op, diags
}

func parseRemoveOp(blk *hclsyntax.Block) (*RemoveOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	staticName, dynName, nDiags := parseAttrName(blk)
	diags = append(diags, nDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "remove", "name", "required", "when", "for_each")...)
	diags = append(diags, checkNoBlocks(blk.Body, "remove")...)

	return &RemoveOp{
		StaticName:  staticName,
		DynamicName: dynName,
		Required:    attrExpr(blk.Body, "required"),
		When:        attrExpr(blk.Body, "when"),
		ForEach:     attrExpr(blk.Body, "for_each"),
		Range:       blk.DefRange(),
	}, diags
}

func parseRenameOp(blk *hclsyntax.Block) (*RenameOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	staticName, dynName, nDiags := parseAttrName(blk)
	diags = append(diags, nDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "rename", "name", "to", "required", "when", "for_each")...)
	diags = append(diags, checkNoBlocks(blk.Body, "rename")...)

	to := attrExpr(blk.Body, "to")
	if to == nil {
		diags = append(diags, missingAttr(blk.DefRange(), "rename", "to"))
	}
	return &RenameOp{
		StaticName:  staticName,
		DynamicName: dynName,
		To:          to,
		Required:    attrExpr(blk.Body, "required"),
		When:        attrExpr(blk.Body, "when"),
		ForEach:     attrExpr(blk.Body, "for_each"),
		Range:       blk.DefRange(),
	}, diags
}

func parsePatchObjectOp(blk *hclsyntax.Block) (*PatchObjectOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	staticName, dynName, nDiags := parseAttrName(blk)
	diags = append(diags, nDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "patch_object", "name", "create_if_missing", "when", "for_each")...)

	op := &PatchObjectOp{
		StaticName:      staticName,
		DynamicName:     dynName,
		CreateIfMissing: attrExpr(blk.Body, "create_if_missing"),
		When:            attrExpr(blk.Body, "when"),
		ForEach:         attrExpr(blk.Body, "for_each"),
		Range:           blk.DefRange(),
	}

	for _, child := range blk.Body.Blocks {
		switch child.Type {
		case "set":
			sk, dk, kd := parseKeyName(child)
			diags = append(diags, kd...)
			diags = append(diags, checkAllowedAttrs(child.Body, "patch_object.set", "key", "value", "expr", "mode", "when", "for_each")...)
			diags = append(diags, checkNoBlocks(child.Body, "patch_object.set")...)
			sub := &ObjectSetOp{
				StaticKey:  sk,
				DynamicKey: dk,
				Value:      attrExpr(child.Body, "value"),
				Expr:       attrExpr(child.Body, "expr"),
				Mode:       attrExpr(child.Body, "mode"),
				When:       attrExpr(child.Body, "when"),
				ForEach:    attrExpr(child.Body, "for_each"),
				Range:      child.DefRange(),
			}
			diags = append(diags, checkValueOrExpr(child.DefRange(), "patch_object.set", sub.Value, sub.Expr)...)
			op.Ops = append(op.Ops, sub)

		case "remove":
			sk, dk, kd := parseKeyName(child)
			diags = append(diags, kd...)
			diags = append(diags, checkAllowedAttrs(child.Body, "patch_object.remove", "key", "when", "for_each")...)
			diags = append(diags, checkNoBlocks(child.Body, "patch_object.remove")...)
			op.Ops = append(op.Ops, &ObjectRemoveOp{
				StaticKey:  sk,
				DynamicKey: dk,
				When:       attrExpr(child.Body, "when"),
				ForEach:    attrExpr(child.Body, "for_each"),
				Range:      child.DefRange(),
			})

		case "rename":
			sk, dk, kd := parseKeyName(child)
			diags = append(diags, kd...)
			diags = append(diags, checkAllowedAttrs(child.Body, "patch_object.rename", "key", "to", "when", "for_each")...)
			diags = append(diags, checkNoBlocks(child.Body, "patch_object.rename")...)
			to := attrExpr(child.Body, "to")
			if to == nil {
				diags = append(diags, missingAttr(child.DefRange(), "patch_object.rename", "to"))
			}
			op.Ops = append(op.Ops, &ObjectRenameOp{
				StaticKey:  sk,
				DynamicKey: dk,
				To:         to,
				When:       attrExpr(child.Body, "when"),
				ForEach:    attrExpr(child.Body, "for_each"),
				Range:      child.DefRange(),
			})

		case "merge":
			if len(child.Labels) != 0 {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Unexpected label on merge block",
					Detail:   "`merge` blocks inside `patch_object` do not take labels.",
					Subject:  &child.LabelRanges[0],
				})
			}
			diags = append(diags, checkAllowedAttrs(child.Body, "patch_object.merge", "value", "mode", "when", "for_each")...)
			diags = append(diags, checkNoBlocks(child.Body, "patch_object.merge")...)
			val := attrExpr(child.Body, "value")
			if val == nil {
				diags = append(diags, missingAttr(child.DefRange(), "patch_object.merge", "value"))
			}
			op.Ops = append(op.Ops, &ObjectMergeOp{
				Value:   val,
				Mode:    attrExpr(child.Body, "mode"),
				When:    attrExpr(child.Body, "when"),
				ForEach: attrExpr(child.Body, "for_each"),
				Range:   child.DefRange(),
			})

		default:
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unsupported block type in patch_object",
				Detail:   fmt.Sprintf("Block type %q is not valid inside `patch_object` (expected `set`, `remove`, `rename`, or `merge`).", child.Type),
				Subject:  &child.TypeRange,
			})
		}
	}

	return op, diags
}

func parseKeyName(blk *hclsyntax.Block) (string, hcl.Expression, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	keyAttr, hasKeyAttr := blk.Body.Attributes["key"]
	switch len(blk.Labels) {
	case 0:
		if !hasKeyAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Missing object key",
				Detail:   fmt.Sprintf("`%s` inside `patch_object` requires either a block label or a `key` attribute.", blk.Type),
				Subject:  &blk.TypeRange,
			})
			return "", nil, diags
		}
		return "", keyAttr.Expr, diags
	case 1:
		if hasKeyAttr {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Conflicting object key",
				Detail:   fmt.Sprintf("Cannot specify both label %q and a `key` attribute.", blk.Labels[0]),
				Subject:  &keyAttr.NameRange,
			})
		}
		return blk.Labels[0], nil, diags
	default:
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Too many labels",
			Detail:   "Expected at most 1 label (the object key).",
			Subject:  &blk.LabelRanges[1],
		})
		return "", nil, diags
	}
}

func parsePatchListOp(blk *hclsyntax.Block) (*PatchListOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	staticName, dynName, nDiags := parseAttrName(blk)
	diags = append(diags, nDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "patch_list", "name", "create_if_missing", "when", "for_each")...)

	op := &PatchListOp{
		StaticName:      staticName,
		DynamicName:     dynName,
		CreateIfMissing: attrExpr(blk.Body, "create_if_missing"),
		When:            attrExpr(blk.Body, "when"),
		ForEach:         attrExpr(blk.Body, "for_each"),
		Range:           blk.DefRange(),
	}

	for _, child := range blk.Body.Blocks {
		if len(child.Labels) != 0 {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unexpected label on patch_list operation",
				Detail:   fmt.Sprintf("`%s` inside `patch_list` does not take labels.", child.Type),
				Subject:  &child.LabelRanges[0],
			})
		}
		switch child.Type {
		case "append", "prepend":
			diags = append(diags, checkAllowedAttrs(child.Body, "patch_list."+child.Type, "value", "expr", "unique", "when", "for_each")...)
			diags = append(diags, checkNoBlocks(child.Body, "patch_list."+child.Type)...)
			sub := &ListInsertOp{
				Kind:    child.Type,
				Value:   attrExpr(child.Body, "value"),
				Expr:    attrExpr(child.Body, "expr"),
				Unique:  attrExpr(child.Body, "unique"),
				When:    attrExpr(child.Body, "when"),
				ForEach: attrExpr(child.Body, "for_each"),
				Range:   child.DefRange(),
			}
			diags = append(diags, checkValueOrExpr(child.DefRange(), "patch_list."+child.Type, sub.Value, sub.Expr)...)
			op.Ops = append(op.Ops, sub)

		case "remove":
			diags = append(diags, checkAllowedAttrs(child.Body, "patch_list.remove", "value", "expr", "when", "for_each")...)
			diags = append(diags, checkNoBlocks(child.Body, "patch_list.remove")...)
			sub := &ListRemoveOp{
				Value:   attrExpr(child.Body, "value"),
				Expr:    attrExpr(child.Body, "expr"),
				When:    attrExpr(child.Body, "when"),
				ForEach: attrExpr(child.Body, "for_each"),
				Range:   child.DefRange(),
			}
			diags = append(diags, checkValueOrExpr(child.DefRange(), "patch_list.remove", sub.Value, sub.Expr)...)
			op.Ops = append(op.Ops, sub)

		case "replace":
			diags = append(diags, checkAllowedAttrs(child.Body, "patch_list.replace", "match_value", "match_expr", "value", "expr", "when", "for_each")...)
			diags = append(diags, checkNoBlocks(child.Body, "patch_list.replace")...)
			sub := &ListReplaceOp{
				MatchValue: attrExpr(child.Body, "match_value"),
				MatchExpr:  attrExpr(child.Body, "match_expr"),
				Value:      attrExpr(child.Body, "value"),
				Expr:       attrExpr(child.Body, "expr"),
				When:       attrExpr(child.Body, "when"),
				ForEach:    attrExpr(child.Body, "for_each"),
				Range:      child.DefRange(),
			}
			if (sub.MatchValue == nil) == (sub.MatchExpr == nil) {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid match specification",
					Detail:   "`patch_list.replace` must specify exactly one of `match_value` or `match_expr`.",
					Subject:  &child.TypeRange,
				})
			}
			diags = append(diags, checkValueOrExpr(child.DefRange(), "patch_list.replace", sub.Value, sub.Expr)...)
			op.Ops = append(op.Ops, sub)

		default:
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unsupported block type in patch_list",
				Detail:   fmt.Sprintf("Block type %q is not valid inside `patch_list` (expected `append`, `prepend`, `remove`, or `replace`).", child.Type),
				Subject:  &child.TypeRange,
			})
		}
	}

	return op, diags
}

func parseAddBlockOp(blk *hclsyntax.Block) (*AddBlockOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	sel, sDiags := parseBlockSelector(blk)
	diags = append(diags, sDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "add_block", "type", "labels", "position", "comment", "when", "for_each")...)

	op := &AddBlockOp{
		Selector: sel,
		Position: attrExpr(blk.Body, "position"),
		Comment:  attrExpr(blk.Body, "comment"),
		When:     attrExpr(blk.Body, "when"),
		ForEach:  attrExpr(blk.Body, "for_each"),
		Range:    blk.DefRange(),
	}

	for _, child := range blk.Body.Blocks {
		if child.Type == "body" {
			if op.Body != nil {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Duplicate body block",
					Detail:   "Only one `body` template block is allowed per `add_block`.",
					Subject:  &child.TypeRange,
				})
				continue
			}
			bt, bDiags := parseBodyTemplate(child)
			diags = append(diags, bDiags...)
			op.Body = bt
			continue
		}
		nested, nDiags := parseOpBlock(child)
		diags = append(diags, nDiags...)
		if nested != nil {
			op.Ops = append(op.Ops, nested)
		}
	}
	return op, diags
}

func parseEnsureBlockOp(blk *hclsyntax.Block) (*EnsureBlockOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	sel, sDiags := parseBlockSelector(blk)
	diags = append(diags, sDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "ensure_block", "type", "labels", "where", "position", "comment", "when", "for_each")...)

	op := &EnsureBlockOp{
		Selector: sel,
		Where:    attrExpr(blk.Body, "where"),
		Position: attrExpr(blk.Body, "position"),
		Comment:  attrExpr(blk.Body, "comment"),
		When:     attrExpr(blk.Body, "when"),
		ForEach:  attrExpr(blk.Body, "for_each"),
		Range:    blk.DefRange(),
	}

	for _, child := range blk.Body.Blocks {
		if child.Type == "body" {
			if op.Body != nil {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Duplicate body block",
					Detail:   "Only one `body` template block is allowed per `ensure_block`.",
					Subject:  &child.TypeRange,
				})
				continue
			}
			bt, bDiags := parseBodyTemplate(child)
			diags = append(diags, bDiags...)
			op.Body = bt
			continue
		}
		nested, nDiags := parseOpBlock(child)
		diags = append(diags, nDiags...)
		if nested != nil {
			op.Ops = append(op.Ops, nested)
		}
	}
	return op, diags
}

func parseBodyTemplate(blk *hclsyntax.Block) (*BodyTemplate, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	if len(blk.Labels) != 0 {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unexpected label on body block",
			Detail:   "`body` template blocks do not take labels.",
			Subject:  &blk.LabelRanges[0],
		})
	}
	return &BodyTemplate{
		Body:       blk.Body,
		OpenBrace:  blk.OpenBraceRange,
		CloseBrace: blk.CloseBraceRange,
		Range:      blk.DefRange(),
	}, diags
}

func parseRemoveBlockOp(blk *hclsyntax.Block) (*RemoveBlockOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	sel, sDiags := parseBlockSelector(blk)
	diags = append(diags, sDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "remove_block", "type", "labels", "where", "when", "for_each")...)

	op := &RemoveBlockOp{
		Selector: sel,
		Where:    attrExpr(blk.Body, "where"),
		When:     attrExpr(blk.Body, "when"),
		ForEach:  attrExpr(blk.Body, "for_each"),
		Range:    blk.DefRange(),
	}

	for _, child := range blk.Body.Blocks {
		if child.Type != "expect" {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unsupported block type in remove_block",
				Detail:   fmt.Sprintf("Only `expect` is allowed inside `remove_block`, got %q.", child.Type),
				Subject:  &child.TypeRange,
			})
			continue
		}
		if op.Expect != nil {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Duplicate expect block",
				Detail:   "Only one `expect` block is allowed per `remove_block`.",
				Subject:  &child.TypeRange,
			})
			continue
		}
		exp, eDiags := parseExpectBlock(child)
		diags = append(diags, eDiags...)
		op.Expect = exp
	}
	return op, diags
}

func parseRenameBlockOp(blk *hclsyntax.Block) (*RenameBlockOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	sel, sDiags := parseBlockSelector(blk)
	diags = append(diags, sDiags...)
	diags = append(diags, checkAllowedAttrs(blk.Body, "rename_block", "type", "labels", "where", "to_type", "to_labels", "update_refs", "when", "for_each")...)

	op := &RenameBlockOp{
		Selector:   sel,
		Where:      attrExpr(blk.Body, "where"),
		ToType:     attrExpr(blk.Body, "to_type"),
		ToLabels:   attrExpr(blk.Body, "to_labels"),
		UpdateRefs: attrExpr(blk.Body, "update_refs"),
		When:       attrExpr(blk.Body, "when"),
		ForEach:    attrExpr(blk.Body, "for_each"),
		Range:      blk.DefRange(),
	}
	if op.ToType == nil && op.ToLabels == nil {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Missing rename target",
			Detail:   "`rename_block` requires at least one of `to_type` or `to_labels`.",
			Subject:  &blk.TypeRange,
		})
	}

	for _, child := range blk.Body.Blocks {
		if child.Type != "expect" {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unsupported block type in rename_block",
				Detail:   fmt.Sprintf("Only `expect` is allowed inside `rename_block`, got %q.", child.Type),
				Subject:  &child.TypeRange,
			})
			continue
		}
		if op.Expect != nil {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Duplicate expect block",
				Detail:   "Only one `expect` block is allowed per `rename_block`.",
				Subject:  &child.TypeRange,
			})
			continue
		}
		exp, eDiags := parseExpectBlock(child)
		diags = append(diags, eDiags...)
		op.Expect = exp
	}
	return op, diags
}

func parseReplaceRefOp(blk *hclsyntax.Block) (*ReplaceRefOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	if len(blk.Labels) != 0 {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unexpected label on replace_ref block",
			Detail:   "`replace_ref` blocks do not take labels.",
			Subject:  &blk.LabelRanges[0],
		})
	}
	diags = append(diags, checkAllowedAttrs(blk.Body, "replace_ref", "from", "to", "when", "for_each")...)
	diags = append(diags, checkNoBlocks(blk.Body, "replace_ref")...)

	from := attrExpr(blk.Body, "from")
	to := attrExpr(blk.Body, "to")
	if from == nil {
		diags = append(diags, missingAttr(blk.DefRange(), "replace_ref", "from"))
	}
	if to == nil {
		diags = append(diags, missingAttr(blk.DefRange(), "replace_ref", "to"))
	}
	return &ReplaceRefOp{
		From:    from,
		To:      to,
		When:    attrExpr(blk.Body, "when"),
		ForEach: attrExpr(blk.Body, "for_each"),
		Range:   blk.DefRange(),
	}, diags
}

func parseAssertOp(blk *hclsyntax.Block) (*AssertOp, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	if len(blk.Labels) != 0 {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unexpected label on assert block",
			Detail:   "`assert` blocks do not take labels.",
			Subject:  &blk.LabelRanges[0],
		})
	}
	diags = append(diags, checkAllowedAttrs(blk.Body, "assert", "condition", "error_message", "when", "for_each")...)
	diags = append(diags, checkNoBlocks(blk.Body, "assert")...)

	cond := attrExpr(blk.Body, "condition")
	msg := attrExpr(blk.Body, "error_message")
	if cond == nil {
		diags = append(diags, missingAttr(blk.DefRange(), "assert", "condition"))
	}
	if msg == nil {
		diags = append(diags, missingAttr(blk.DefRange(), "assert", "error_message"))
	}
	return &AssertOp{
		Condition:    cond,
		ErrorMessage: msg,
		When:         attrExpr(blk.Body, "when"),
		ForEach:      attrExpr(blk.Body, "for_each"),
		Range:        blk.DefRange(),
	}, diags
}

func attrExpr(body *hclsyntax.Body, name string) hcl.Expression {
	if a, ok := body.Attributes[name]; ok {
		return a.Expr
	}
	return nil
}

func checkAllowedAttrs(body *hclsyntax.Body, blockKind string, allowed ...string) hcl.Diagnostics {
	set := make(map[string]struct{}, len(allowed))
	for _, a := range allowed {
		set[a] = struct{}{}
	}
	var diags hcl.Diagnostics
	for _, name := range sortedAttrNames(body.Attributes) {
		if _, ok := set[name]; !ok {
			attr := body.Attributes[name]
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unsupported argument",
				Detail:   fmt.Sprintf("Argument %q is not supported in `%s`.", name, blockKind),
				Subject:  &attr.NameRange,
			})
		}
	}
	return diags
}

func checkNoBlocks(body *hclsyntax.Body, blockKind string) hcl.Diagnostics {
	var diags hcl.Diagnostics
	for _, blk := range body.Blocks {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Unsupported block",
			Detail:   fmt.Sprintf("Nested block %q is not supported in `%s`.", blk.Type, blockKind),
			Subject:  &blk.TypeRange,
		})
	}
	return diags
}

func checkValueOrExpr(rng hcl.Range, blockKind string, val, expr hcl.Expression) hcl.Diagnostics {
	if val != nil && expr != nil {
		return hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Conflicting value and expr",
			Detail:   fmt.Sprintf("`%s` cannot specify both `value` and `expr`.", blockKind),
			Subject:  &rng,
		}}
	}
	if val == nil && expr == nil {
		return hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Missing value or expr",
			Detail:   fmt.Sprintf("`%s` must specify either `value` or `expr`.", blockKind),
			Subject:  &rng,
		}}
	}
	return nil
}

func missingAttr(rng hcl.Range, blockKind, attr string) *hcl.Diagnostic {
	return &hcl.Diagnostic{
		Severity: hcl.DiagError,
		Summary:  "Missing required argument",
		Detail:   fmt.Sprintf("`%s` requires argument %q.", blockKind, attr),
		Subject:  &rng,
	}
}

func typeErr(rng hcl.Range, attr, want string) *hcl.Diagnostic {
	return &hcl.Diagnostic{
		Severity: hcl.DiagError,
		Summary:  "Invalid argument type",
		Detail:   fmt.Sprintf("Argument %q must be a %s.", attr, want),
		Subject:  &rng,
	}
}

func sortedAttrNames(attrs hclsyntax.Attributes) []string {
	names := make([]string, 0, len(attrs))
	for k := range attrs {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}
