// Package hclpatch provides an HCL-native DSL and Go library for reliably
// patching Terraform and arbitrary HCL2 files with dynamic parameters,
// structural AST-aware edits, and minimal-diff formatting preservation.
package hclpatch

import (
	"bytes"
	"fmt"
	"os"

	"github.com/hashicorp/hcl/v2"
	"github.com/kalliora/hclpatch/internal/dsl"
	"github.com/kalliora/hclpatch/internal/engine"
	"github.com/zclconf/go-cty/cty"
)

// Meta contains optional metadata declared in a patch's `patch { ... }` block.
type Meta struct {
	Name        string
	Description string
	Version     string
}

// ParamSpec describes a parameter declared via a `param "<name>" { ... }` block.
type ParamSpec struct {
	Name        string
	Description string
	Type        cty.Type
	Required    bool
}

// Change records a single applied mutation during Patch.Apply.
type Change struct {
	Op       string
	Path     string
	Action   string // "created", "updated", "deleted", "renamed"
	Location hcl.Range
}

// Result holds the output of applying a Patch or PatchSet.
type Result struct {
	Bytes   []byte
	Changed bool
	Changes []Change
}

// Diff returns a unified diff between original and r.Bytes.
// Returns an empty string if there are no differences.
func (r *Result) Diff(original []byte, filename string) string {
	return unifiedDiff(original, r.Bytes, filename)
}

// Patch is an immutable, compiled HCL patch definition safe for concurrent use.
type Patch struct {
	doc *dsl.Document
}

// BodySchema returns an hcl.BodySchema describing the top-level block types
// recognized by hclpatch.
func BodySchema() *hcl.BodySchema {
	return dsl.BodySchema()
}

// BlockHeaderSchema returns an hcl.BlockHeaderSchema for embedding an hclpatch
// block (such as `patch { ... }` or `patch "name" { ... }`) in a host HCL schema.
func BlockHeaderSchema(blockType string, labelNames ...string) hcl.BlockHeaderSchema {
	return dsl.BlockHeaderSchema(blockType, labelNames...)
}

// Parse compiles an hclpatch HCL document from bytes.
func Parse(src []byte, filename string) (*Patch, hcl.Diagnostics) {
	cp := append([]byte(nil), src...)
	doc, diags := dsl.Parse(cp, filename)
	if diags.HasErrors() {
		return nil, diags
	}
	return &Patch{doc: doc}, diags
}

// ParseFile reads and compiles an hclpatch HCL file from disk.
func ParseFile(path string) (*Patch, hcl.Diagnostics) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Failed to read patch file",
			Detail:   err.Error(),
		}}
	}
	return Parse(src, path)
}

// ParseBody compiles an embedded hcl.Body (for example, from a nested block in a
// higher-level HCL file or a gohcl `hcl:",remain"` field).
//
// src should be the raw bytes of the outer HCL file so quasiquoted `expr = ...`
// and `body { ... }` blocks can preserve verbatim HCL syntax.
func ParseBody(body hcl.Body, src []byte, filename string) (*Patch, hcl.Diagnostics) {
	var cp []byte
	if src != nil {
		cp = append([]byte(nil), src...)
	}
	doc, diags := dsl.ParseBody(body, cp, filename)
	if diags.HasErrors() {
		return nil, diags
	}
	return &Patch{doc: doc}, diags
}

// ParsePartialBody extracts hclpatch blocks from an embedded hcl.Body and returns
// the compiled Patch along with the remaining unconsumed hcl.Body.
func ParsePartialBody(body hcl.Body, src []byte, filename string) (*Patch, hcl.Body, hcl.Diagnostics) {
	var cp []byte
	if src != nil {
		cp = append([]byte(nil), src...)
	}
	doc, remain, diags := dsl.ParsePartialBody(body, cp, filename)
	if diags.HasErrors() {
		return nil, body, diags
	}
	return &Patch{doc: doc}, remain, diags
}

// Meta returns the metadata declared in the patch's `patch { ... }` block.
func (p *Patch) Meta() Meta {
	return Meta{
		Name:        p.doc.Meta.Name,
		Description: p.doc.Meta.Description,
		Version:     p.doc.Meta.Version,
	}
}

// Params returns the parameter specifications declared in the patch.
func (p *Patch) Params() []ParamSpec {
	out := make([]ParamSpec, len(p.doc.Params))
	for i, param := range p.doc.Params {
		out[i] = ParamSpec{
			Name:        param.Name,
			Description: param.Description,
			Type:        param.Type,
			Required:    param.Default == nil,
		}
	}
	return out
}

type applyConfig struct {
	goParams         map[string]any
	ctyParams        map[string]cty.Value
	parentCtx        *hcl.EvalContext
	strictFormatting *bool
	validateOutput   bool
}

// ApplyOption configures Patch.Apply or PatchSet.Apply.
type ApplyOption func(*applyConfig)

// WithParams provides dynamic input parameters using standard Go values
// (string, bool, numbers, slices, map[string]..., or cty.Value).
func WithParams(params map[string]any) ApplyOption {
	return func(c *applyConfig) {
		if c.goParams == nil {
			c.goParams = make(map[string]any, len(params))
		}
		for k, v := range params {
			c.goParams[k] = v
		}
	}
}

// WithCtyParams provides dynamic input parameters directly as cty.Value values.
func WithCtyParams(params map[string]cty.Value) ApplyOption {
	return func(c *applyConfig) {
		if c.ctyParams == nil {
			c.ctyParams = make(map[string]cty.Value, len(params))
		}
		for k, v := range params {
			c.ctyParams[k] = v
		}
	}
}

// WithParentEvalContext exposes outer host HCL variables and functions to the patch.
func WithParentEvalContext(ctx *hcl.EvalContext) ApplyOption {
	return func(c *applyConfig) {
		c.parentCtx = ctx
	}
}

// WithStrictFormatting controls whether full hclwrite.Format is run on the output.
// By default (false), untouched lines are preserved byte-for-byte for minimal diffs.
func WithStrictFormatting(enabled bool) ApplyOption {
	return func(c *applyConfig) {
		c.strictFormatting = &enabled
	}
}

// WithValidateOutput controls whether the patched output is re-parsed with hclsyntax
// before returning. Enabled by default.
func WithValidateOutput(enabled bool) ApplyOption {
	return func(c *applyConfig) {
		c.validateOutput = enabled
	}
}

// Apply executes the patch against target HCL bytes and returns the patched Result.
// The input slice is never mutated; if execution fails, no partial result is returned.
func (p *Patch) Apply(target []byte, filename string, opts ...ApplyOption) (*Result, hcl.Diagnostics) {
	cfg := applyConfig{
		validateOutput: true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	mergedParams := make(map[string]cty.Value, len(cfg.goParams)+len(cfg.ctyParams))
	var diags hcl.Diagnostics
	for k, v := range cfg.goParams {
		cv, err := GoToCty(v)
		if err != nil {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Invalid parameter value",
				Detail:   fmt.Sprintf("Parameter %q: %s", k, err.Error()),
			})
			continue
		}
		mergedParams[k] = cv
	}
	for k, v := range cfg.ctyParams {
		mergedParams[k] = v
	}
	if diags.HasErrors() {
		return nil, diags
	}

	boundParams, locals, pDiags := bindParamsAndLocals(p.doc, cfg.parentCtx, mergedParams)
	diags = append(diags, pDiags...)
	if diags.HasErrors() {
		return nil, diags
	}

	doc, dDiags := engine.NewDocument(target, filename)
	diags = append(diags, dDiags...)
	if diags.HasErrors() {
		return nil, diags
	}

	strictFmt := false
	if p.doc.Meta.Format != nil {
		strictFmt = *p.doc.Meta.Format
	}
	if cfg.strictFormatting != nil {
		strictFmt = *cfg.strictFormatting
	}

	exec := engine.NewExecutor(p.doc, doc, engine.ExecOptions{
		ParentCtx:        cfg.parentCtx,
		Params:           boundParams,
		Locals:           locals,
		StrictFormatting: strictFmt,
		ValidateOutput:   cfg.validateOutput,
	})
	execDiags := exec.Run()
	diags = append(diags, execDiags...)
	if diags.HasErrors() {
		return nil, diags
	}

	engChanges := doc.Changes()
	changes := make([]Change, len(engChanges))
	for i, ch := range engChanges {
		changes[i] = Change{
			Op:       ch.Op,
			Path:     ch.Path,
			Action:   ch.Action,
			Location: ch.Location,
		}
	}

	return &Result{
		Bytes:   doc.Bytes(),
		Changed: doc.Changed(),
		Changes: changes,
	}, diags
}

// PatchSet chains multiple patches sequentially and atomically.
type PatchSet struct {
	patches []*Patch
}

// NewPatchSet creates a PatchSet from an ordered sequence of patches.
func NewPatchSet(patches ...*Patch) *PatchSet {
	cp := make([]*Patch, len(patches))
	copy(cp, patches)
	return &PatchSet{patches: cp}
}

// Apply runs each patch in order against target. If any patch fails, an error
// diagnostic is returned and no result is emitted.
func (ps *PatchSet) Apply(target []byte, filename string, opts ...ApplyOption) (*Result, hcl.Diagnostics) {
	cur := append([]byte(nil), target...)
	var allChanges []Change
	var allDiags hcl.Diagnostics

	for _, p := range ps.patches {
		// Filter params to those declared by this patch so shared param maps work across PatchSets.
		res, diags := p.applyFiltered(cur, filename, opts...)
		allDiags = append(allDiags, diags...)
		if diags.HasErrors() {
			return nil, allDiags
		}
		cur = res.Bytes
		allChanges = append(allChanges, res.Changes...)
	}

	return &Result{
		Bytes:   cur,
		Changed: !bytes.Equal(target, cur),
		Changes: allChanges,
	}, allDiags
}

func (p *Patch) applyFiltered(target []byte, filename string, opts ...ApplyOption) (*Result, hcl.Diagnostics) {
	cfg := applyConfig{validateOutput: true}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	declared := make(map[string]struct{}, len(p.doc.Params))
	for _, dp := range p.doc.Params {
		declared[dp.Name] = struct{}{}
	}
	filteredGo := make(map[string]any)
	for k, v := range cfg.goParams {
		if _, ok := declared[k]; ok {
			filteredGo[k] = v
		}
	}
	filteredCty := make(map[string]cty.Value)
	for k, v := range cfg.ctyParams {
		if _, ok := declared[k]; ok {
			filteredCty[k] = v
		}
	}
	var filteredOpts []ApplyOption
	if len(filteredGo) > 0 {
		filteredOpts = append(filteredOpts, WithParams(filteredGo))
	}
	if len(filteredCty) > 0 {
		filteredOpts = append(filteredOpts, WithCtyParams(filteredCty))
	}
	if cfg.parentCtx != nil {
		filteredOpts = append(filteredOpts, WithParentEvalContext(cfg.parentCtx))
	}
	if cfg.strictFormatting != nil {
		filteredOpts = append(filteredOpts, WithStrictFormatting(*cfg.strictFormatting))
	}
	filteredOpts = append(filteredOpts, WithValidateOutput(cfg.validateOutput))
	return p.Apply(target, filename, filteredOpts...)
}
