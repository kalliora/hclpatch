package engine

import (
	"bytes"
	"fmt"
	"math/big"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/kalliora/hclpatch/internal/astsplice"
	"github.com/kalliora/hclpatch/internal/dsl"
	"github.com/kalliora/hclpatch/internal/eval"
	"github.com/kalliora/hclpatch/internal/selector"
	"github.com/zclconf/go-cty/cty"
)

// ExecOptions configures a single execution run.
type ExecOptions struct {
	ParentCtx        *hcl.EvalContext
	Params           map[string]cty.Value
	Locals           map[string]cty.Value
	StrictFormatting bool
	ValidateOutput   bool
}

// Executor runs a compiled dsl.Document against a target Document.
type Executor struct {
	patchDoc *dsl.Document
	target   *Document
	opts     ExecOptions
}

// NewExecutor creates an Executor for a patch document and target document.
func NewExecutor(patchDoc *dsl.Document, target *Document, opts ExecOptions) *Executor {
	return &Executor{
		patchDoc: patchDoc,
		target:   target,
		opts:     opts,
	}
}

// Run executes all operations in document order.
func (e *Executor) Run() hcl.Diagnostics {
	diags := e.execOps(nil, nil, e.patchDoc.Ops)
	if diags.HasErrors() {
		return diags
	}
	if e.opts.StrictFormatting {
		e.target.FormatStrict()
	}
	if e.opts.ValidateOutput {
		vDiags := e.target.ValidateOutput()
		diags = append(diags, vDiags...)
	}
	return diags
}

func (e *Executor) makeCtx(path []int, eachVal *cty.Value) (*hcl.EvalContext, hcl.Diagnostics) {
	_, _, sbody, sblk, src, err := e.target.ResolveBody(path)
	if err != nil {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Internal target resolution error",
			Detail:   err.Error(),
		}}
	}
	scope := &eval.TargetScope{
		Body: sbody,
		Src:  src,
	}
	if sblk != nil {
		scope.BlockType = sblk.Type
		scope.Labels = sblk.Labels
	}
	return eval.NewContext(e.opts.ParentCtx, e.opts.Params, e.opts.Locals, eachVal, scope), nil
}

func (e *Executor) execOps(path []int, eachVal *cty.Value, ops []dsl.Op) hcl.Diagnostics {
	var diags hcl.Diagnostics
	for _, op := range ops {
		d := e.execOp(path, eachVal, op)
		diags = append(diags, d...)
		if diags.HasErrors() {
			return diags
		}
	}
	return diags
}

func (e *Executor) withForEachAndWhen(
	path []int,
	outerEach *cty.Value,
	forEachExpr hcl.Expression,
	whenExpr hcl.Expression,
	fn func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics,
) hcl.Diagnostics {
	if forEachExpr == nil {
		ctx, diags := e.makeCtx(path, outerEach)
		if diags.HasErrors() {
			return diags
		}
		ok, wDiags := evalWhen(whenExpr, ctx)
		diags = append(diags, wDiags...)
		if diags.HasErrors() || !ok {
			return diags
		}
		return fn(ctx, outerEach)
	}

	baseCtx, diags := e.makeCtx(path, outerEach)
	if diags.HasErrors() {
		return diags
	}
	entries, fDiags := expandForEach(forEachExpr, baseCtx)
	diags = append(diags, fDiags...)
	if diags.HasErrors() {
		return diags
	}

	for _, entry := range entries {
		ev := entry
		ctx, cDiags := e.makeCtx(path, &ev)
		diags = append(diags, cDiags...)
		if diags.HasErrors() {
			return diags
		}
		ok, wDiags := evalWhen(whenExpr, ctx)
		diags = append(diags, wDiags...)
		if diags.HasErrors() {
			return diags
		}
		if !ok {
			continue
		}
		d := fn(ctx, &ev)
		diags = append(diags, d...)
		if diags.HasErrors() {
			return diags
		}
	}
	return diags
}

func (e *Executor) execOp(path []int, outerEach *cty.Value, op dsl.Op) hcl.Diagnostics {
	switch o := op.(type) {
	case *dsl.SelectOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics {
			return e.execSelect(path, ctx, eachVal, o)
		})
	case *dsl.SetOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
			return e.execSet(path, ctx, o)
		})
	case *dsl.RemoveOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
			return e.execRemove(path, ctx, o)
		})
	case *dsl.RenameOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
			return e.execRename(path, ctx, o)
		})
	case *dsl.PatchObjectOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics {
			return e.execPatchObject(path, ctx, eachVal, o)
		})
	case *dsl.PatchListOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics {
			return e.execPatchList(path, ctx, eachVal, o)
		})
	case *dsl.AddBlockOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics {
			return e.execAddBlock(path, ctx, eachVal, o)
		})
	case *dsl.EnsureBlockOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics {
			return e.execEnsureBlock(path, ctx, eachVal, o)
		})
	case *dsl.RemoveBlockOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics {
			return e.execRemoveBlock(path, ctx, eachVal, o)
		})
	case *dsl.RenameBlockOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, eachVal *cty.Value) hcl.Diagnostics {
			return e.execRenameBlock(path, ctx, eachVal, o)
		})
	case *dsl.ReplaceRefOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
			return e.execReplaceRef(path, ctx, o)
		})
	case *dsl.AssertOp:
		return e.withForEachAndWhen(path, outerEach, o.ForEach, o.When, func(ctx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
			return e.execAssert(ctx, o)
		})
	default:
		return hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Unknown operation",
			Detail:   fmt.Sprintf("Unsupported operation type %T.", op),
		}}
	}
}

func (e *Executor) resolveSelector(sel dsl.BlockSelector, ctx *hcl.EvalContext) (selector.Spec, hcl.Diagnostics) {
	var spec selector.Spec
	if sel.HasStatic {
		spec.Type = sel.StaticType
		spec.Labels = append([]string(nil), sel.StaticLabels...)
	} else {
		typ, diags := evalString(sel.DynamicType, ctx, "type")
		if diags.HasErrors() {
			return spec, diags
		}
		spec.Type = typ
	}
	if sel.DynamicLabels != nil {
		lbls, diags := evalStringList(sel.DynamicLabels, ctx, "labels")
		if diags.HasErrors() {
			return spec, diags
		}
		spec.Labels = lbls
	}
	return spec, nil
}

func (e *Executor) matchChildBlocks(
	path []int,
	spec selector.Spec,
	whereExpr hcl.Expression,
	eachVal *cty.Value,
	opRange hcl.Range,
) ([]int, hcl.Diagnostics) {
	_, _, sbody, _, src, err := e.target.ResolveBody(path)
	if err != nil {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Internal target resolution error",
			Detail:   err.Error(),
		}}
	}
	var matched []int
	for i, blk := range sbody.Blocks {
		ok, err := spec.Match(blk.Type, blk.Labels)
		if err != nil {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Invalid block selector",
				Detail:   err.Error(),
				Subject:  &opRange,
			}}
		}
		if !ok {
			continue
		}
		if whereExpr != nil {
			childScope := &eval.TargetScope{
				Body:      blk.Body,
				Src:       src,
				BlockType: blk.Type,
				Labels:    blk.Labels,
			}
			childCtx := eval.NewContext(e.opts.ParentCtx, e.opts.Params, e.opts.Locals, eachVal, childScope)
			pass, wDiags := evalBool(whereExpr, childCtx, "where")
			if wDiags.HasErrors() {
				return nil, wDiags
			}
			if !pass {
				continue
			}
		}
		matched = append(matched, i)
	}
	return matched, nil
}

func (e *Executor) checkExpect(
	spec selector.Spec,
	exp *dsl.Expect,
	count int,
	ctx *hcl.EvalContext,
	opRange hcl.Range,
) hcl.Diagnostics {
	if exp == nil {
		// Non-wildcard selectors require at least 1 match by default.
		if !spec.IsWildcard() && count < 1 {
			return hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Selector matched no blocks",
				Detail:   fmt.Sprintf("Non-wildcard selector `%s` matched 0 blocks in %s (add `expect { min = 0 }` to allow optional matches).", spec.String(), e.target.Filename()),
				Subject:  &opRange,
			}}
		}
		return nil
	}

	var diags hcl.Diagnostics
	if exp.Exact != nil {
		want, d := evalInt(exp.Exact, ctx, "exact")
		diags = append(diags, d...)
		if !d.HasErrors() && count != want {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Match count expectation failed",
				Detail:   fmt.Sprintf("Selector `%s` matched %d block(s) in %s, expected exact = %d.", spec.String(), count, e.target.Filename(), want),
				Subject:  &exp.Range,
			})
		}
	}
	if exp.Min != nil {
		want, d := evalInt(exp.Min, ctx, "min")
		diags = append(diags, d...)
		if !d.HasErrors() && count < want {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Match count expectation failed",
				Detail:   fmt.Sprintf("Selector `%s` matched %d block(s) in %s, expected min = %d.", spec.String(), count, e.target.Filename(), want),
				Subject:  &exp.Range,
			})
		}
	}
	if exp.Max != nil {
		want, d := evalInt(exp.Max, ctx, "max")
		diags = append(diags, d...)
		if !d.HasErrors() && count > want {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Match count expectation failed",
				Detail:   fmt.Sprintf("Selector `%s` matched %d block(s) in %s, expected max = %d.", spec.String(), count, e.target.Filename(), want),
				Subject:  &exp.Range,
			})
		}
	}
	return diags
}

func (e *Executor) execSelect(path []int, ctx *hcl.EvalContext, eachVal *cty.Value, op *dsl.SelectOp) hcl.Diagnostics {
	spec, diags := e.resolveSelector(op.Selector, ctx)
	if diags.HasErrors() {
		return diags
	}
	matches, mDiags := e.matchChildBlocks(path, spec, op.Where, eachVal, op.Range)
	diags = append(diags, mDiags...)
	if diags.HasErrors() {
		return diags
	}
	eDiags := e.checkExpect(spec, op.Expect, len(matches), ctx, op.Range)
	diags = append(diags, eDiags...)
	if diags.HasErrors() {
		return diags
	}

	for _, idx := range matches {
		childPath := append(append([]int(nil), path...), idx)
		if d := e.execOps(childPath, eachVal, op.Ops); d.HasErrors() {
			return append(diags, d...)
		}
	}
	return diags
}

func (e *Executor) execSet(path []int, ctx *hcl.EvalContext, op *dsl.SetOp) hcl.Diagnostics {
	name, diags := resolveName(op.StaticName, op.DynamicName, ctx, "name")
	if diags.HasErrors() {
		return diags
	}
	mode, mDiags := evalMode(op.Mode, ctx)
	diags = append(diags, mDiags...)
	if diags.HasErrors() {
		return diags
	}
	comment, cDiags := evalOptionalString(op.Comment, ctx, "comment")
	diags = append(diags, cDiags...)
	if diags.HasErrors() {
		return diags
	}

	wbody, _, sbody, _, src, err := e.target.ResolveBody(path)
	if err != nil {
		return internalErr(err, op.Range)
	}

	existingAttr, exists := sbody.Attributes[name]
	if exists && mode == "create_only" {
		return diags
	}
	if !exists && mode == "update_only" {
		return diags
	}

	var curExprBytes []byte
	if exists {
		er := existingAttr.Expr.Range()
		curExprBytes = src[er.Start.Byte:er.End.Byte]
	}

	newExprBytes, rDiags := e.renderValueOrExpr(op.Value, op.Expr, ctx, curExprBytes)
	diags = append(diags, rDiags...)
	if diags.HasErrors() {
		return diags
	}

	if exists {
		if astsplice.TokensEqual(curExprBytes, newExprBytes) {
			return diags // Idempotent no-op.
		}
		// Surgical replacement preserves attribute position, leading comments, and trailing inline comments.
		er := existingAttr.Expr.Range()
		indent := LineIndentAt(src, existingAttr.NameRange.Start.Byte)
		indented := indentMultilineBytes(newExprBytes, indent)
		if err := e.target.ReplaceBytes(er.Start.Byte, er.End.Byte, indented); err != nil {
			return internalErr(err, op.Range)
		}
		e.target.RecordChange(Change{
			Op:       "set",
			Path:     e.target.FormatPath(path, name),
			Action:   "updated",
			Location: existingAttr.Range(),
		})
		return diags
	}

	// Creating a new attribute via hclwrite.
	exprNode, pDiags := hclwrite.ParseExpression(newExprBytes, e.target.Filename(), hcl.InitialPos)
	if pDiags.HasErrors() {
		return append(diags, pDiags...)
	}
	if comment != "" {
		appendCommentTokens(wbody, comment)
	}
	wbody.SetAttributeRaw(name, exprNode.BuildTokens(nil))
	e.target.MarkDirty()
	e.target.RecordChange(Change{
		Op:     "set",
		Path:   e.target.FormatPath(path, name),
		Action: "created",
	})
	return diags
}

func (e *Executor) execRemove(path []int, ctx *hcl.EvalContext, op *dsl.RemoveOp) hcl.Diagnostics {
	name, diags := resolveName(op.StaticName, op.DynamicName, ctx, "name")
	if diags.HasErrors() {
		return diags
	}
	req, rDiags := evalOptionalBool(op.Required, ctx, "required", false)
	diags = append(diags, rDiags...)
	if diags.HasErrors() {
		return diags
	}

	wbody, _, sbody, _, _, err := e.target.ResolveBody(path)
	if err != nil {
		return internalErr(err, op.Range)
	}

	attr, exists := sbody.Attributes[name]
	if !exists {
		if req {
			return append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Required attribute not found",
				Detail:   fmt.Sprintf("Attribute %q was not found at %s.", name, e.target.FormatPath(path, "")),
				Subject:  &op.Range,
			})
		}
		return diags
	}

	wbody.RemoveAttribute(name)
	e.target.MarkDirty()
	e.target.RecordChange(Change{
		Op:       "remove",
		Path:     e.target.FormatPath(path, name),
		Action:   "deleted",
		Location: attr.Range(),
	})
	return diags
}

func (e *Executor) execRename(path []int, ctx *hcl.EvalContext, op *dsl.RenameOp) hcl.Diagnostics {
	oldName, diags := resolveName(op.StaticName, op.DynamicName, ctx, "name")
	if diags.HasErrors() {
		return diags
	}
	newName, tDiags := evalString(op.To, ctx, "to")
	diags = append(diags, tDiags...)
	if diags.HasErrors() {
		return diags
	}
	req, rDiags := evalOptionalBool(op.Required, ctx, "required", false)
	diags = append(diags, rDiags...)
	if diags.HasErrors() {
		return diags
	}
	if oldName == newName {
		return diags
	}

	_, _, sbody, _, _, err := e.target.ResolveBody(path)
	if err != nil {
		return internalErr(err, op.Range)
	}
	attr, exists := sbody.Attributes[oldName]
	if !exists {
		if req {
			return append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Required attribute not found for rename",
				Detail:   fmt.Sprintf("Attribute %q was not found at %s.", oldName, e.target.FormatPath(path, "")),
				Subject:  &op.Range,
			})
		}
		return diags
	}
	if _, clash := sbody.Attributes[newName]; clash {
		return append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Target attribute already exists",
			Detail:   fmt.Sprintf("Cannot rename attribute %q to %q because %q already exists.", oldName, newName, newName),
			Subject:  &op.Range,
		})
	}
	if !hclsyntax.ValidIdentifier(newName) {
		return append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Invalid attribute name",
			Detail:   fmt.Sprintf("%q is not a valid HCL identifier.", newName),
			Subject:  op.To.Range().Ptr(),
		})
	}

	// Surgical rename of the attribute identifier preserves position, spacing, and comments.
	if err := e.target.ReplaceBytes(attr.NameRange.Start.Byte, attr.NameRange.End.Byte, []byte(newName)); err != nil {
		return internalErr(err, op.Range)
	}
	e.target.RecordChange(Change{
		Op:       "rename",
		Path:     e.target.FormatPath(path, oldName+" -> "+newName),
		Action:   "renamed",
		Location: attr.NameRange,
	})
	return diags
}

func (e *Executor) execPatchObject(path []int, ctx *hcl.EvalContext, outerEach *cty.Value, op *dsl.PatchObjectOp) hcl.Diagnostics {
	name, diags := resolveName(op.StaticName, op.DynamicName, ctx, "name")
	if diags.HasErrors() {
		return diags
	}
	createIfMissing, cDiags := evalOptionalBool(op.CreateIfMissing, ctx, "create_if_missing", false)
	diags = append(diags, cDiags...)
	if diags.HasErrors() {
		return diags
	}

	wbody, _, sbody, _, src, err := e.target.ResolveBody(path)
	if err != nil {
		return internalErr(err, op.Range)
	}

	attr, exists := sbody.Attributes[name]
	createdAttr := false
	if !exists {
		if !createIfMissing {
			return diags
		}
		wbody.SetAttributeRaw(name, hclwrite.Tokens{
			{Type: hclsyntax.TokenOBrace, Bytes: []byte("{")},
			{Type: hclsyntax.TokenCBrace, Bytes: []byte("}")},
		})
		e.target.MarkDirty()
		createdAttr = true
		_, _, sbody, _, src, err = e.target.ResolveBody(path)
		if err != nil {
			return internalErr(err, op.Range)
		}
		attr = sbody.Attributes[name]
	}

	er := attr.Expr.Range()
	baseIndent := LineIndentAt(src, attr.NameRange.Start.Byte)
	editor, err := astsplice.NewObjectEditor(src[er.Start.Byte:er.End.Byte], e.target.Filename(), baseIndent)
	if err != nil {
		return append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Cannot patch_object on non-object attribute",
			Detail:   fmt.Sprintf("Attribute %q: %s", name, err.Error()),
			Subject:  &op.Range,
		})
	}

	objChanged := createdAttr
	var pendingChanges []Change

	for _, sub := range op.Ops {
		switch s := sub.(type) {
		case *dsl.ObjectSetOp:
			d := e.withForEachAndWhen(path, outerEach, s.ForEach, s.When, func(subCtx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
				key, kd := resolveName(s.StaticKey, s.DynamicKey, subCtx, "key")
				if kd.HasErrors() {
					return kd
				}
				mode, md := evalMode(s.Mode, subCtx)
				if md.HasErrors() {
					return md
				}
				curVal, _ := editor.GetRawValue(key)
				valBytes, vd := e.renderValueOrExpr(s.Value, s.Expr, subCtx, curVal)
				if vd.HasErrors() {
					return vd
				}
				action, changed, err := editor.Set(key, valBytes, mode)
				if err != nil {
					return internalErr(err, s.Range)
				}
				if changed {
					objChanged = true
					pendingChanges = append(pendingChanges, Change{
						Op:       "patch_object.set",
						Path:     e.target.FormatPath(path, fmt.Sprintf("%s[%q]", name, key)),
						Action:   action,
						Location: attr.Range(),
					})
				}
				return nil
			})
			diags = append(diags, d...)
			if diags.HasErrors() {
				return diags
			}

		case *dsl.ObjectRemoveOp:
			d := e.withForEachAndWhen(path, outerEach, s.ForEach, s.When, func(subCtx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
				key, kd := resolveName(s.StaticKey, s.DynamicKey, subCtx, "key")
				if kd.HasErrors() {
					return kd
				}
				changed, err := editor.Remove(key)
				if err != nil {
					return internalErr(err, s.Range)
				}
				if changed {
					objChanged = true
					pendingChanges = append(pendingChanges, Change{
						Op:       "patch_object.remove",
						Path:     e.target.FormatPath(path, fmt.Sprintf("%s[%q]", name, key)),
						Action:   "deleted",
						Location: attr.Range(),
					})
				}
				return nil
			})
			diags = append(diags, d...)
			if diags.HasErrors() {
				return diags
			}

		case *dsl.ObjectRenameOp:
			d := e.withForEachAndWhen(path, outerEach, s.ForEach, s.When, func(subCtx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
				oldKey, kd := resolveName(s.StaticKey, s.DynamicKey, subCtx, "key")
				if kd.HasErrors() {
					return kd
				}
				newKey, td := evalString(s.To, subCtx, "to")
				if td.HasErrors() {
					return td
				}
				changed, err := editor.Rename(oldKey, newKey)
				if err != nil {
					return hcl.Diagnostics{{
						Severity: hcl.DiagError,
						Summary:  "Object key rename failed",
						Detail:   err.Error(),
						Subject:  &s.Range,
					}}
				}
				if changed {
					objChanged = true
					pendingChanges = append(pendingChanges, Change{
						Op:       "patch_object.rename",
						Path:     e.target.FormatPath(path, fmt.Sprintf("%s[%q -> %q]", name, oldKey, newKey)),
						Action:   "renamed",
						Location: attr.Range(),
					})
				}
				return nil
			})
			diags = append(diags, d...)
			if diags.HasErrors() {
				return diags
			}

		case *dsl.ObjectMergeOp:
			d := e.withForEachAndWhen(path, outerEach, s.ForEach, s.When, func(subCtx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
				val, vd := s.Value.Value(subCtx)
				if vd.HasErrors() {
					return vd
				}
				if val.IsNull() || !val.IsKnown() {
					return nil
				}
				if !val.Type().IsMapType() && !val.Type().IsObjectType() {
					return hcl.Diagnostics{{
						Severity: hcl.DiagError,
						Summary:  "Invalid merge value",
						Detail:   fmt.Sprintf("`merge.value` must evaluate to a map or object, got %s.", val.Type().FriendlyName()),
						Subject:  s.Value.Range().Ptr(),
					}}
				}
				mode, md := evalMode(s.Mode, subCtx)
				if md.HasErrors() {
					return md
				}
				// Sort keys for deterministic output.
				m := val.AsValueMap()
				keys := make([]string, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					valBytes := hclwrite.TokensForValue(m[k]).Bytes()
					action, changed, err := editor.Set(k, valBytes, mode)
					if err != nil {
						return internalErr(err, s.Range)
					}
					if changed {
						objChanged = true
						pendingChanges = append(pendingChanges, Change{
							Op:       "patch_object.merge",
							Path:     e.target.FormatPath(path, fmt.Sprintf("%s[%q]", name, k)),
							Action:   action,
							Location: attr.Range(),
						})
					}
				}
				return nil
			})
			diags = append(diags, d...)
			if diags.HasErrors() {
				return diags
			}
		}
	}

	if objChanged {
		if err := e.target.ReplaceBytes(er.Start.Byte, er.End.Byte, editor.Bytes()); err != nil {
			return internalErr(err, op.Range)
		}
		if createdAttr {
			e.target.RecordChange(Change{
				Op:     "patch_object",
				Path:   e.target.FormatPath(path, name),
				Action: "created",
			})
		}
		for _, ch := range pendingChanges {
			e.target.RecordChange(ch)
		}
	}
	return diags
}

func (e *Executor) execPatchList(path []int, ctx *hcl.EvalContext, outerEach *cty.Value, op *dsl.PatchListOp) hcl.Diagnostics {
	name, diags := resolveName(op.StaticName, op.DynamicName, ctx, "name")
	if diags.HasErrors() {
		return diags
	}
	createIfMissing, cDiags := evalOptionalBool(op.CreateIfMissing, ctx, "create_if_missing", false)
	diags = append(diags, cDiags...)
	if diags.HasErrors() {
		return diags
	}

	wbody, _, sbody, _, src, err := e.target.ResolveBody(path)
	if err != nil {
		return internalErr(err, op.Range)
	}

	attr, exists := sbody.Attributes[name]
	createdAttr := false
	if !exists {
		if !createIfMissing {
			return diags
		}
		wbody.SetAttributeRaw(name, hclwrite.Tokens{
			{Type: hclsyntax.TokenOBrack, Bytes: []byte("[")},
			{Type: hclsyntax.TokenCBrack, Bytes: []byte("]")},
		})
		e.target.MarkDirty()
		createdAttr = true
		_, _, sbody, _, src, err = e.target.ResolveBody(path)
		if err != nil {
			return internalErr(err, op.Range)
		}
		attr = sbody.Attributes[name]
	}

	er := attr.Expr.Range()
	baseIndent := LineIndentAt(src, attr.NameRange.Start.Byte)
	editor, err := astsplice.NewListEditor(src[er.Start.Byte:er.End.Byte], e.target.Filename(), baseIndent)
	if err != nil {
		return append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Cannot patch_list on non-list attribute",
			Detail:   fmt.Sprintf("Attribute %q: %s", name, err.Error()),
			Subject:  &op.Range,
		})
	}

	listChanged := createdAttr
	var pendingChanges []Change

	for _, sub := range op.Ops {
		switch s := sub.(type) {
		case *dsl.ListInsertOp:
			d := e.withForEachAndWhen(path, outerEach, s.ForEach, s.When, func(subCtx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
				unique, ud := evalOptionalBool(s.Unique, subCtx, "unique", false)
				if ud.HasErrors() {
					return ud
				}
				elemBytes, matchVal, rd := e.renderValueOrExprWithVal(s.Value, s.Expr, subCtx)
				if rd.HasErrors() {
					return rd
				}
				var changed bool
				var err error
				if s.Kind == "prepend" {
					changed, err = editor.Prepend(elemBytes, unique, matchVal)
				} else {
					changed, err = editor.Append(elemBytes, unique, matchVal)
				}
				if err != nil {
					return internalErr(err, s.Range)
				}
				if changed {
					listChanged = true
					pendingChanges = append(pendingChanges, Change{
						Op:       "patch_list." + s.Kind,
						Path:     e.target.FormatPath(path, name),
						Action:   "updated",
						Location: attr.Range(),
					})
				}
				return nil
			})
			diags = append(diags, d...)
			if diags.HasErrors() {
				return diags
			}

		case *dsl.ListRemoveOp:
			d := e.withForEachAndWhen(path, outerEach, s.ForEach, s.When, func(subCtx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
				elemBytes, matchVal, rd := e.renderValueOrExprWithVal(s.Value, s.Expr, subCtx)
				if rd.HasErrors() {
					return rd
				}
				changed, err := editor.Remove(matchVal, elemBytes)
				if err != nil {
					return internalErr(err, s.Range)
				}
				if changed {
					listChanged = true
					pendingChanges = append(pendingChanges, Change{
						Op:       "patch_list.remove",
						Path:     e.target.FormatPath(path, name),
						Action:   "deleted",
						Location: attr.Range(),
					})
				}
				return nil
			})
			diags = append(diags, d...)
			if diags.HasErrors() {
				return diags
			}

		case *dsl.ListReplaceOp:
			d := e.withForEachAndWhen(path, outerEach, s.ForEach, s.When, func(subCtx *hcl.EvalContext, _ *cty.Value) hcl.Diagnostics {
				matchBytes, matchVal, md := e.renderValueOrExprWithVal(s.MatchValue, s.MatchExpr, subCtx)
				if md.HasErrors() {
					return md
				}
				newBytes, _, nd := e.renderValueOrExprWithVal(s.Value, s.Expr, subCtx)
				if nd.HasErrors() {
					return nd
				}
				changed, err := editor.Replace(matchVal, matchBytes, newBytes)
				if err != nil {
					return internalErr(err, s.Range)
				}
				if changed {
					listChanged = true
					pendingChanges = append(pendingChanges, Change{
						Op:       "patch_list.replace",
						Path:     e.target.FormatPath(path, name),
						Action:   "updated",
						Location: attr.Range(),
					})
				}
				return nil
			})
			diags = append(diags, d...)
			if diags.HasErrors() {
				return diags
			}
		}
	}

	if listChanged {
		if err := e.target.ReplaceBytes(er.Start.Byte, er.End.Byte, editor.Bytes()); err != nil {
			return internalErr(err, op.Range)
		}
		if createdAttr {
			e.target.RecordChange(Change{
				Op:     "patch_list",
				Path:   e.target.FormatPath(path, name),
				Action: "created",
			})
		}
		for _, ch := range pendingChanges {
			e.target.RecordChange(ch)
		}
	}
	return diags
}

func (e *Executor) execAddBlock(path []int, ctx *hcl.EvalContext, eachVal *cty.Value, op *dsl.AddBlockOp) hcl.Diagnostics {
	spec, diags := e.resolveSelector(op.Selector, ctx)
	if diags.HasErrors() {
		return diags
	}
	pos, pDiags := evalPosition(op.Position, ctx)
	diags = append(diags, pDiags...)
	if diags.HasErrors() {
		return diags
	}
	comment, cDiags := evalOptionalString(op.Comment, ctx, "comment")
	diags = append(diags, cDiags...)
	if diags.HasErrors() {
		return diags
	}

	newIdx, insDiags := e.insertBlock(path, spec.Type, spec.Labels, pos, comment, op.Body, ctx, op.Range)
	diags = append(diags, insDiags...)
	if diags.HasErrors() {
		return diags
	}
	e.target.RecordChange(Change{
		Op:     "add_block",
		Path:   e.target.FormatPath(append(append([]int(nil), path...), newIdx), ""),
		Action: "created",
	})

	if len(op.Ops) > 0 {
		childPath := append(append([]int(nil), path...), newIdx)
		diags = append(diags, e.execOps(childPath, eachVal, op.Ops)...)
	}
	return diags
}

func (e *Executor) execEnsureBlock(path []int, ctx *hcl.EvalContext, eachVal *cty.Value, op *dsl.EnsureBlockOp) hcl.Diagnostics {
	spec, diags := e.resolveSelector(op.Selector, ctx)
	if diags.HasErrors() {
		return diags
	}
	matches, mDiags := e.matchChildBlocks(path, spec, op.Where, eachVal, op.Range)
	diags = append(diags, mDiags...)
	if diags.HasErrors() {
		return diags
	}

	if len(matches) > 0 {
		for _, idx := range matches {
			childPath := append(append([]int(nil), path...), idx)
			if d := e.execOps(childPath, eachVal, op.Ops); d.HasErrors() {
				return append(diags, d...)
			}
		}
		return diags
	}

	// Block does not exist yet: create it (cannot create if selector uses wildcards).
	if spec.IsWildcard() {
		return append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Cannot create block with wildcard selector",
			Detail:   fmt.Sprintf("`ensure_block` found 0 matches for `%s` and cannot create a block whose type or labels contain wildcards.", spec.String()),
			Subject:  &op.Range,
		})
	}
	pos, pDiags := evalPosition(op.Position, ctx)
	diags = append(diags, pDiags...)
	if diags.HasErrors() {
		return diags
	}
	comment, cDiags := evalOptionalString(op.Comment, ctx, "comment")
	diags = append(diags, cDiags...)
	if diags.HasErrors() {
		return diags
	}

	newIdx, insDiags := e.insertBlock(path, spec.Type, spec.Labels, pos, comment, op.Body, ctx, op.Range)
	diags = append(diags, insDiags...)
	if diags.HasErrors() {
		return diags
	}
	e.target.RecordChange(Change{
		Op:     "ensure_block",
		Path:   e.target.FormatPath(append(append([]int(nil), path...), newIdx), ""),
		Action: "created",
	})

	if len(op.Ops) > 0 {
		childPath := append(append([]int(nil), path...), newIdx)
		diags = append(diags, e.execOps(childPath, eachVal, op.Ops)...)
	}
	return diags
}

func (e *Executor) insertBlock(
	path []int,
	blockType string,
	labels []string,
	position string,
	comment string,
	tmpl *dsl.BodyTemplate,
	ctx *hcl.EvalContext,
	opRange hcl.Range,
) (int, hcl.Diagnostics) {
	var bodyBytes []byte
	if tmpl != nil {
		b, diags := eval.SpliceBody(e.patchDoc.Src, tmpl.Body, tmpl.OpenBrace, tmpl.CloseBrace, ctx)
		if diags.HasErrors() {
			return -1, diags
		}
		bodyBytes = b
	}

	// Build block bytes via hclwrite for clean formatting.
	var hdr bytes.Buffer
	if comment != "" {
		for _, line := range strings.Split(comment, "\n") {
			hdr.WriteString("# ")
			hdr.WriteString(line)
			hdr.WriteByte('\n')
		}
	}
	hdr.WriteString(blockType)
	for _, l := range labels {
		hdr.WriteByte(' ')
		hdr.WriteString(fmt.Sprintf("%q", l))
	}
	hdr.WriteString(" {\n")
	if len(bodyBytes) > 0 {
		hdr.Write(bodyBytes)
		if !bytes.HasSuffix(bodyBytes, []byte("\n")) {
			hdr.WriteByte('\n')
		}
	}
	hdr.WriteString("}\n")

	formattedBlock := hclwrite.Format(hdr.Bytes())

	wbody, _, sbody, sblk, src, err := e.target.ResolveBody(path)
	if err != nil {
		return -1, internalErr(err, opRange)
	}

	if position == "start" {
		if len(path) == 0 {
			// Prepend at top of root file.
			var repl bytes.Buffer
			repl.Write(formattedBlock)
			if len(bytes.TrimSpace(src)) > 0 {
				repl.WriteByte('\n')
			}
			if err := e.target.ReplaceBytes(0, 0, repl.Bytes()); err != nil {
				return -1, internalErr(err, opRange)
			}
			return 0, nil
		}
		// Prepend inside a nested block right after its opening '{'.
		parentIndent := LineIndentAt(src, sblk.TypeRange.Start.Byte)
		childIndent := parentIndent + "  "
		indented := indentAllLines(formattedBlock, childIndent)
		insertPos := sblk.OpenBraceRange.End.Byte
		var repl bytes.Buffer
		repl.WriteByte('\n')
		repl.Write(indented)
		if err := e.target.ReplaceBytes(insertPos, insertPos, repl.Bytes()); err != nil {
			return -1, internalErr(err, opRange)
		}
		return 0, nil
	}

	// Default position == "end": append cleanly using hclwrite.
	tmpFile, pDiags := hclwrite.ParseConfig(formattedBlock, e.target.Filename(), hcl.InitialPos)
	if pDiags.HasErrors() {
		return -1, pDiags
	}
	if len(sbody.Attributes) > 0 || len(sbody.Blocks) > 0 {
		wbody.AppendNewline()
	}
	if comment != "" {
		appendCommentTokens(wbody, comment)
	}
	// Copy the block (without duplicating the comment already attached to hdr).
	newBlk := tmpFile.Body().Blocks()[0]
	// Re-build clean block without leading comment tokens if comment was already added above.
	if comment != "" {
		clean := hclwrite.NewBlock(blockType, labels)
		if len(bodyBytes) > 0 {
			clean.Body().AppendUnstructuredTokens(newBlk.Body().BuildTokens(nil))
		}
		wbody.AppendBlock(clean)
	} else {
		wbody.AppendBlock(newBlk)
	}
	e.target.MarkDirty()
	return len(sbody.Blocks), nil
}

func (e *Executor) execRemoveBlock(path []int, ctx *hcl.EvalContext, eachVal *cty.Value, op *dsl.RemoveBlockOp) hcl.Diagnostics {
	spec, diags := e.resolveSelector(op.Selector, ctx)
	if diags.HasErrors() {
		return diags
	}
	matches, mDiags := e.matchChildBlocks(path, spec, op.Where, eachVal, op.Range)
	diags = append(diags, mDiags...)
	if diags.HasErrors() {
		return diags
	}
	eDiags := e.checkExpect(spec, op.Expect, len(matches), ctx, op.Range)
	diags = append(diags, eDiags...)
	if diags.HasErrors() {
		return diags
	}

	// Remove in reverse index order so earlier indices remain valid.
	for i := len(matches) - 1; i >= 0; i-- {
		idx := matches[i]
		wbody, _, sbody, _, _, err := e.target.ResolveBody(path)
		if err != nil {
			return internalErr(err, op.Range)
		}
		blkPath := append(append([]int(nil), path...), idx)
		formattedPath := e.target.FormatPath(blkPath, "")
		loc := sbody.Blocks[idx].DefRange()
		wbody.RemoveBlock(wbody.Blocks()[idx])
		e.target.MarkDirty()
		e.target.RecordChange(Change{
			Op:       "remove_block",
			Path:     formattedPath,
			Action:   "deleted",
			Location: loc,
		})
	}
	return diags
}

func (e *Executor) execRenameBlock(path []int, ctx *hcl.EvalContext, eachVal *cty.Value, op *dsl.RenameBlockOp) hcl.Diagnostics {
	spec, diags := e.resolveSelector(op.Selector, ctx)
	if diags.HasErrors() {
		return diags
	}
	matches, mDiags := e.matchChildBlocks(path, spec, op.Where, eachVal, op.Range)
	diags = append(diags, mDiags...)
	if diags.HasErrors() {
		return diags
	}
	eDiags := e.checkExpect(spec, op.Expect, len(matches), ctx, op.Range)
	diags = append(diags, eDiags...)
	if diags.HasErrors() {
		return diags
	}

	var newType string
	hasNewType := false
	if op.ToType != nil {
		t, d := evalString(op.ToType, ctx, "to_type")
		diags = append(diags, d...)
		if diags.HasErrors() {
			return diags
		}
		newType = t
		hasNewType = true
	}

	var newLabels []string
	hasNewLabels := false
	if op.ToLabels != nil {
		ls, d := evalStringList(op.ToLabels, ctx, "to_labels")
		diags = append(diags, d...)
		if diags.HasErrors() {
			return diags
		}
		newLabels = ls
		hasNewLabels = true
	}

	updateRefs, uDiags := evalOptionalBool(op.UpdateRefs, ctx, "update_refs", false)
	diags = append(diags, uDiags...)
	if diags.HasErrors() {
		return diags
	}

	for _, idx := range matches {
		wbody, _, sbody, _, _, err := e.target.ResolveBody(path)
		if err != nil {
			return internalErr(err, op.Range)
		}
		wblk := wbody.Blocks()[idx]
		sblk := sbody.Blocks[idx]
		oldType := wblk.Type()
		oldLabels := append([]string(nil), wblk.Labels()...)

		targetType := oldType
		if hasNewType {
			targetType = newType
		}
		targetLabels := oldLabels
		if hasNewLabels {
			targetLabels = newLabels
		}
		if targetType == oldType && slicesEqual(targetLabels, oldLabels) {
			continue
		}

		oldPath := e.target.FormatPath(append(append([]int(nil), path...), idx), "")
		if hasNewType {
			wblk.SetType(targetType)
		}
		if hasNewLabels {
			wblk.SetLabels(targetLabels)
		}
		e.target.MarkDirty()
		e.target.RecordChange(Change{
			Op:       "rename_block",
			Path:     oldPath,
			Action:   "renamed",
			Location: sblk.DefRange(),
		})

		if updateRefs {
			fromRef, toRef := inferBlockRefPrefix(oldType, oldLabels, targetType, targetLabels)
			if len(fromRef) > 0 && len(toRef) > 0 && !slicesEqual(fromRef, toRef) {
				renameRefsInBody(e.target.wfile.Body(), fromRef, toRef)
				e.target.MarkDirty()
			}
		}
	}
	return diags
}

func (e *Executor) execReplaceRef(path []int, ctx *hcl.EvalContext, op *dsl.ReplaceRefOp) hcl.Diagnostics {
	from, diags := evalStringList(op.From, ctx, "from")
	if diags.HasErrors() {
		return diags
	}
	to, tDiags := evalStringList(op.To, ctx, "to")
	diags = append(diags, tDiags...)
	if diags.HasErrors() {
		return diags
	}
	if len(from) == 0 || len(to) == 0 {
		return append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Empty reference path",
			Detail:   "`replace_ref` requires non-empty `from` and `to` string lists.",
			Subject:  &op.Range,
		})
	}

	wbody, _, _, _, _, err := e.target.ResolveBody(path)
	if err != nil {
		return internalErr(err, op.Range)
	}
	before := e.target.Bytes()
	renameRefsInBody(wbody, from, to)
	after := e.target.Bytes()
	if !bytes.Equal(before, after) {
		e.target.MarkDirty()
		e.target.RecordChange(Change{
			Op:     "replace_ref",
			Path:   e.target.FormatPath(path, strings.Join(from, ".")+" -> "+strings.Join(to, ".")),
			Action: "updated",
		})
	}
	return diags
}

func (e *Executor) execAssert(ctx *hcl.EvalContext, op *dsl.AssertOp) hcl.Diagnostics {
	ok, diags := evalBool(op.Condition, ctx, "condition")
	if diags.HasErrors() {
		return diags
	}
	if ok {
		return nil
	}
	msg, mDiags := evalString(op.ErrorMessage, ctx, "error_message")
	diags = append(diags, mDiags...)
	if mDiags.HasErrors() {
		msg = "Assertion condition evaluated to false."
	}
	diags = append(diags, &hcl.Diagnostic{
		Severity: hcl.DiagError,
		Summary:  "Patch assertion failed",
		Detail:   msg,
		Subject:  &op.Range,
	})
	return diags
}

func (e *Executor) renderValueOrExpr(
	valExpr hcl.Expression,
	rawExpr hcl.Expression,
	ctx *hcl.EvalContext,
	currentExpr []byte,
) ([]byte, hcl.Diagnostics) {
	if valExpr != nil {
		val, diags := valExpr.Value(ctx)
		if diags.HasErrors() {
			return nil, diags
		}
		return bytes.TrimSpace(hclwrite.TokensForValue(val).Bytes()), diags
	}
	out, diags := eval.SpliceExpr(e.patchDoc.Src, rawExpr, ctx, currentExpr)
	if diags.HasErrors() {
		return nil, diags
	}
	return bytes.TrimSpace(out), diags
}

func (e *Executor) renderValueOrExprWithVal(
	valExpr hcl.Expression,
	rawExpr hcl.Expression,
	ctx *hcl.EvalContext,
) ([]byte, cty.Value, hcl.Diagnostics) {
	if valExpr != nil {
		val, diags := valExpr.Value(ctx)
		if diags.HasErrors() {
			return nil, cty.NilVal, diags
		}
		return bytes.TrimSpace(hclwrite.TokensForValue(val).Bytes()), val, diags
	}
	out, diags := eval.SpliceExpr(e.patchDoc.Src, rawExpr, ctx, nil)
	if diags.HasErrors() {
		return nil, cty.NilVal, diags
	}
	return bytes.TrimSpace(out), cty.NilVal, diags
}

func renameRefsInBody(body *hclwrite.Body, from, to []string) {
	for _, attr := range body.Attributes() {
		attr.Expr().RenameVariablePrefix(from, to)
	}
	for _, blk := range body.Blocks() {
		renameRefsInBody(blk.Body(), from, to)
	}
}

// inferBlockRefPrefix maps Terraform/HCL block declarations to their standard reference prefixes.
func inferBlockRefPrefix(oldType string, oldLabels []string, newType string, newLabels []string) ([]string, []string) {
	build := func(typ string, labels []string) []string {
		switch typ {
		case "resource":
			if len(labels) == 2 {
				return []string{labels[0], labels[1]}
			}
		case "data":
			if len(labels) == 2 {
				return []string{"data", labels[0], labels[1]}
			}
		case "variable":
			if len(labels) == 1 {
				return []string{"var", labels[0]}
			}
		case "module":
			if len(labels) == 1 {
				return []string{"module", labels[0]}
			}
		default:
			if len(labels) > 0 {
				return append([]string{typ}, labels...)
			}
		}
		return nil
	}
	return build(oldType, oldLabels), build(newType, newLabels)
}

func expandForEach(expr hcl.Expression, ctx *hcl.EvalContext) ([]cty.Value, hcl.Diagnostics) {
	val, diags := expr.Value(ctx)
	if diags.HasErrors() {
		return nil, diags
	}
	if val.IsNull() || !val.IsKnown() {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid for_each value",
			Detail:   "`for_each` must be a known, non-null map, object, list, tuple, or set.",
			Subject:  expr.Range().Ptr(),
		}}
	}
	ty := val.Type()
	switch {
	case ty.IsMapType() || ty.IsObjectType():
		m := val.AsValueMap()
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]cty.Value, 0, len(keys))
		for _, k := range keys {
			out = append(out, cty.ObjectVal(map[string]cty.Value{
				"key":   cty.StringVal(k),
				"value": m[k],
			}))
		}
		return out, nil

	case ty.IsSetType():
		elems := val.AsValueSlice()
		out := make([]cty.Value, 0, len(elems))
		for _, el := range elems {
			out = append(out, cty.ObjectVal(map[string]cty.Value{
				"key":   el,
				"value": el,
			}))
		}
		return out, nil

	case ty.IsListType() || ty.IsTupleType():
		elems := val.AsValueSlice()
		out := make([]cty.Value, 0, len(elems))
		for i, el := range elems {
			out = append(out, cty.ObjectVal(map[string]cty.Value{
				"key":   cty.NumberIntVal(int64(i)),
				"value": el,
			}))
		}
		return out, nil

	default:
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid for_each value",
			Detail:   fmt.Sprintf("`for_each` requires a map, object, set, list, or tuple; got %s.", ty.FriendlyName()),
			Subject:  expr.Range().Ptr(),
		}}
	}
}

func resolveName(static string, dyn hcl.Expression, ctx *hcl.EvalContext, attr string) (string, hcl.Diagnostics) {
	if static != "" {
		return static, nil
	}
	return evalString(dyn, ctx, attr)
}

func evalWhen(expr hcl.Expression, ctx *hcl.EvalContext) (bool, hcl.Diagnostics) {
	if expr == nil {
		return true, nil
	}
	return evalBool(expr, ctx, "when")
}

func evalBool(expr hcl.Expression, ctx *hcl.EvalContext, name string) (bool, hcl.Diagnostics) {
	val, diags := expr.Value(ctx)
	if diags.HasErrors() {
		return false, diags
	}
	if val.IsNull() || !val.IsKnown() || val.Type() != cty.Bool {
		return false, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid boolean expression",
			Detail:   fmt.Sprintf("`%s` must evaluate to a known boolean value.", name),
			Subject:  expr.Range().Ptr(),
		}}
	}
	return val.True(), diags
}

func evalOptionalBool(expr hcl.Expression, ctx *hcl.EvalContext, name string, def bool) (bool, hcl.Diagnostics) {
	if expr == nil {
		return def, nil
	}
	return evalBool(expr, ctx, name)
}

func evalString(expr hcl.Expression, ctx *hcl.EvalContext, name string) (string, hcl.Diagnostics) {
	val, diags := expr.Value(ctx)
	if diags.HasErrors() {
		return "", diags
	}
	if val.IsNull() || !val.IsKnown() || val.Type() != cty.String {
		return "", hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid string expression",
			Detail:   fmt.Sprintf("`%s` must evaluate to a known string value.", name),
			Subject:  expr.Range().Ptr(),
		}}
	}
	return val.AsString(), diags
}

func evalOptionalString(expr hcl.Expression, ctx *hcl.EvalContext, name string) (string, hcl.Diagnostics) {
	if expr == nil {
		return "", nil
	}
	return evalString(expr, ctx, name)
}

func evalStringList(expr hcl.Expression, ctx *hcl.EvalContext, name string) ([]string, hcl.Diagnostics) {
	val, diags := expr.Value(ctx)
	if diags.HasErrors() {
		return nil, diags
	}
	if val.IsNull() || !val.IsKnown() || (!val.Type().IsListType() && !val.Type().IsTupleType() && !val.Type().IsSetType()) {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid string list expression",
			Detail:   fmt.Sprintf("`%s` must evaluate to a list of strings.", name),
			Subject:  expr.Range().Ptr(),
		}}
	}
	elems := val.AsValueSlice()
	out := make([]string, len(elems))
	for i, el := range elems {
		if el.IsNull() || !el.IsKnown() || el.Type() != cty.String {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Invalid list element",
				Detail:   fmt.Sprintf("Element %d of `%s` must be a known string.", i, name),
				Subject:  expr.Range().Ptr(),
			}}
		}
		out[i] = el.AsString()
	}
	return out, diags
}

func evalInt(expr hcl.Expression, ctx *hcl.EvalContext, name string) (int, hcl.Diagnostics) {
	val, diags := expr.Value(ctx)
	if diags.HasErrors() {
		return 0, diags
	}
	if val.IsNull() || !val.IsKnown() || val.Type() != cty.Number {
		return 0, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid number expression",
			Detail:   fmt.Sprintf("`%s` must evaluate to an integer.", name),
			Subject:  expr.Range().Ptr(),
		}}
	}
	n, acc := val.AsBigFloat().Int64()
	if acc != big.Exact || n < 0 {
		return 0, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid integer expression",
			Detail:   fmt.Sprintf("`%s` must evaluate to a non-negative integer.", name),
			Subject:  expr.Range().Ptr(),
		}}
	}
	return int(n), diags
}

func evalMode(expr hcl.Expression, ctx *hcl.EvalContext) (string, hcl.Diagnostics) {
	if expr == nil {
		return "upsert", nil
	}
	m, diags := evalString(expr, ctx, "mode")
	if diags.HasErrors() {
		return "", diags
	}
	switch m {
	case "upsert", "create_only", "update_only":
		return m, nil
	default:
		return "", hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid mode",
			Detail:   fmt.Sprintf("`mode` must be one of \"upsert\", \"create_only\", or \"update_only\"; got %q.", m),
			Subject:  expr.Range().Ptr(),
		}}
	}
}

func evalPosition(expr hcl.Expression, ctx *hcl.EvalContext) (string, hcl.Diagnostics) {
	if expr == nil {
		return "end", nil
	}
	p, diags := evalString(expr, ctx, "position")
	if diags.HasErrors() {
		return "", diags
	}
	switch p {
	case "end", "start":
		return p, nil
	default:
		return "", hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid position",
			Detail:   fmt.Sprintf("`position` must be \"end\" or \"start\"; got %q.", p),
			Subject:  expr.Range().Ptr(),
		}}
	}
}

func appendCommentTokens(body *hclwrite.Body, comment string) {
	var toks hclwrite.Tokens
	for _, line := range strings.Split(comment, "\n") {
		toks = append(toks, &hclwrite.Token{
			Type:  hclsyntax.TokenComment,
			Bytes: []byte("# " + line + "\n"),
		})
	}
	body.AppendUnstructuredTokens(toks)
}

func indentMultilineBytes(val []byte, indent string) []byte {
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

func indentAllLines(b []byte, indent string) []byte {
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != "" {
			lines[i] = indent + line
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func internalErr(err error, rng hcl.Range) hcl.Diagnostics {
	return hcl.Diagnostics{{
		Severity: hcl.DiagError,
		Summary:  "Patch execution error",
		Detail:   err.Error(),
		Subject:  &rng,
	}}
}
