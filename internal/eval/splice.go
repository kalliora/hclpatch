package eval

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"
)

// SpliceExpr renders a quasiquoted `expr = ...` expression from the patch source,
// evaluating `eval(...)`, `raw(...)`, and `current()` (and their `hclpatch_*` aliases)
// while preserving all other target HCL verbatim.
func SpliceExpr(
	patchSrc []byte,
	expr hcl.Expression,
	ctx *hcl.EvalContext,
	currentExpr []byte,
) ([]byte, hcl.Diagnostics) {
	if len(patchSrc) == 0 {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Missing patch source bytes for quasiquoted expression",
			Detail:   "Evaluating `expr` requires the original patch source bytes to be passed to ParseBody.",
			Subject:  expr.Range().Ptr(),
		}}
	}
	synExpr, ok := expr.(hclsyntax.Expression)
	if !ok {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Unsupported expression syntax",
			Detail:   "Quasiquoted `expr` requires native HCL syntax.",
			Subject:  expr.Range().Ptr(),
		}}
	}
	rng := synExpr.Range()
	out, diags := spliceRegion(patchSrc, rng.Start.Byte, rng.End.Byte, synExpr, ctx, currentExpr)
	if diags.HasErrors() {
		return nil, diags
	}
	// Validate the resulting expression is valid HCL.
	if _, vDiags := hclsyntax.ParseExpression(out, rng.Filename, hcl.InitialPos); vDiags.HasErrors() {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Invalid spliced HCL expression",
			Detail:   fmt.Sprintf("Rendered expression %q is not valid HCL: %s", strings.TrimSpace(string(out)), vDiags.Error()),
			Subject:  &rng,
		})
		return nil, diags
	}
	return out, diags
}

// SpliceBody renders a quasiquoted `body { ... }` template from the patch source,
// evaluating `eval(...)` and `raw(...)` splices and returning normalized HCL config bytes.
func SpliceBody(
	patchSrc []byte,
	body *hclsyntax.Body,
	openBrace hcl.Range,
	closeBrace hcl.Range,
	ctx *hcl.EvalContext,
) ([]byte, hcl.Diagnostics) {
	if len(patchSrc) == 0 {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Missing patch source bytes for body template",
			Detail:   "Evaluating `body { ... }` requires the original patch source bytes to be passed to ParseBody.",
			Subject:  &openBrace,
		}}
	}
	start := openBrace.End.Byte
	end := closeBrace.Start.Byte
	if start > end || start < 0 || end > len(patchSrc) {
		return nil, hcl.Diagnostics{{
			Severity: hcl.DiagError,
			Summary:  "Invalid body template range",
			Detail:   "Could not slice `body { ... }` from patch source.",
			Subject:  &openBrace,
		}}
	}

	out, diags := spliceRegion(patchSrc, start, end, body, ctx, nil)
	if diags.HasErrors() {
		return nil, diags
	}
	out = dedentBody(out)

	// Validate the rendered body is valid HCL.
	if _, vDiags := hclsyntax.ParseConfig(out, openBrace.Filename, hcl.InitialPos); vDiags.HasErrors() {
		diags = append(diags, &hcl.Diagnostic{
			Severity: hcl.DiagError,
			Summary:  "Invalid spliced HCL body",
			Detail:   fmt.Sprintf("Rendered body template is not valid HCL: %s", vDiags.Error()),
			Subject:  &openBrace,
		})
		return nil, diags
	}
	return out, diags
}

type spliceSite struct {
	call           *hclsyntax.FunctionCallExpr
	kind           string // "eval", "raw", "current"
	inQuotedString bool
	replaceStart   int // byte offset in patchSrc
	replaceEnd     int // byte offset in patchSrc
}

func spliceRegion(
	patchSrc []byte,
	baseStart int,
	baseEnd int,
	root hclsyntax.Node,
	ctx *hcl.EvalContext,
	currentExpr []byte,
) ([]byte, hcl.Diagnostics) {
	var diags hcl.Diagnostics
	var rawCalls []*hclsyntax.FunctionCallExpr
	var quotedTemplates []*hclsyntax.TemplateExpr

	_ = hclsyntax.VisitAll(root, func(node hclsyntax.Node) hcl.Diagnostics {
		switch n := node.(type) {
		case *hclsyntax.FunctionCallExpr:
			if spliceKind(n.Name) != "" {
				rawCalls = append(rawCalls, n)
			}
		case *hclsyntax.TemplateExpr:
			if n.SrcRange.Start.Byte >= 0 && n.SrcRange.Start.Byte < len(patchSrc) && patchSrc[n.SrcRange.Start.Byte] == '"' {
				quotedTemplates = append(quotedTemplates, n)
			}
		}
		return nil
	})

	// Discard nested splice calls (e.g., if an eval() argument somehow contains another).
	var outerCalls []*hclsyntax.FunctionCallExpr
	for _, c := range rawCalls {
		cr := c.Range()
		nested := false
		for _, other := range rawCalls {
			if other == c {
				continue
			}
			or := other.Range()
			if or.Start.Byte <= cr.Start.Byte && cr.End.Byte <= or.End.Byte {
				nested = true
				break
			}
		}
		if !nested {
			outerCalls = append(outerCalls, c)
		}
	}

	sites := make([]spliceSite, 0, len(outerCalls))
	for _, call := range outerCalls {
		rng := call.Range()
		site := spliceSite{
			call:         call,
			kind:         spliceKind(call.Name),
			replaceStart: rng.Start.Byte,
			replaceEnd:   rng.End.Byte,
		}
		// Check if call is directly wrapped in `${...}` inside a quoted string template.
		if site.kind == "eval" {
			if s, e, ok := enclosingQuotedInterpolation(patchSrc, call, quotedTemplates); ok {
				site.inQuotedString = true
				site.replaceStart = s
				site.replaceEnd = e
			}
		}
		sites = append(sites, site)
	}

	// Sort descending by start offset so back-to-front replacement preserves earlier offsets.
	sort.Slice(sites, func(i, j int) bool {
		return sites[i].replaceStart > sites[j].replaceStart
	})

	buf := append([]byte(nil), patchSrc[baseStart:baseEnd]...)

	for _, site := range sites {
		repl, rDiags := evalSpliceSite(site, ctx, currentExpr)
		diags = append(diags, rDiags...)
		if rDiags.HasErrors() {
			continue
		}
		relStart := site.replaceStart - baseStart
		relEnd := site.replaceEnd - baseStart
		if relStart < 0 || relEnd > len(buf) || relStart > relEnd {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Internal splice offset error",
				Detail:   "Splice range fell outside the enclosing expression or body.",
				Subject:  site.call.Range().Ptr(),
			})
			continue
		}
		next := make([]byte, 0, len(buf)-(relEnd-relStart)+len(repl))
		next = append(next, buf[:relStart]...)
		next = append(next, repl...)
		next = append(next, buf[relEnd:]...)
		buf = next
	}

	if diags.HasErrors() {
		return nil, diags
	}
	return buf, diags
}

func spliceKind(name string) string {
	switch name {
	case "eval", "hclpatch_eval":
		return "eval"
	case "raw", "hclpatch_raw":
		return "raw"
	case "current", "hclpatch_current":
		return "current"
	default:
		return ""
	}
}

func enclosingQuotedInterpolation(
	src []byte,
	call *hclsyntax.FunctionCallExpr,
	quotedTemplates []*hclsyntax.TemplateExpr,
) (int, int, bool) {
	cr := call.Range()
	inTemplate := false
	for _, tmpl := range quotedTemplates {
		for _, part := range tmpl.Parts {
			if part == call {
				inTemplate = true
				break
			}
		}
		if inTemplate {
			break
		}
	}
	if !inTemplate {
		return 0, 0, false
	}
	// Scan backward past whitespace for "${" (not "${~").
	i := cr.Start.Byte - 1
	for i >= 0 && (src[i] == ' ' || src[i] == '\t') {
		i--
	}
	if i < 1 || src[i] != '{' || src[i-1] != '$' {
		return 0, 0, false
	}
	start := i - 1

	// Scan forward past whitespace for "}".
	j := cr.End.Byte
	for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
		j++
	}
	if j >= len(src) || src[j] != '}' {
		return 0, 0, false
	}
	end := j + 1
	return start, end, true
}

func evalSpliceSite(site spliceSite, ctx *hcl.EvalContext, currentExpr []byte) ([]byte, hcl.Diagnostics) {
	rng := site.call.Range()
	switch site.kind {
	case "eval":
		if len(site.call.Args) != 1 {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Invalid eval() call",
				Detail:   fmt.Sprintf("`%s()` expects exactly 1 argument, got %d.", site.call.Name, len(site.call.Args)),
				Subject:  &rng,
			}}
		}
		val, diags := site.call.Args[0].Value(ctx)
		if diags.HasErrors() {
			return nil, diags
		}
		if site.inQuotedString {
			if s, ok := formatForQuotedTemplate(val); ok {
				return s, nil
			}
			// Fallback: keep `${...}` wrapper with literal value inside.
			lit := hclwrite.TokensForValue(val).Bytes()
			return append(append([]byte("${"), lit...), '}'), nil
		}
		return hclwrite.TokensForValue(val).Bytes(), nil

	case "raw":
		if len(site.call.Args) != 1 {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Invalid raw() call",
				Detail:   fmt.Sprintf("`%s()` expects exactly 1 argument, got %d.", site.call.Name, len(site.call.Args)),
				Subject:  &rng,
			}}
		}
		val, diags := site.call.Args[0].Value(ctx)
		if diags.HasErrors() {
			return nil, diags
		}
		if val.IsNull() || !val.IsKnown() || val.Type() != cty.String {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Invalid raw() argument",
				Detail:   fmt.Sprintf("`%s()` argument must evaluate to a known non-null string.", site.call.Name),
				Subject:  site.call.Args[0].Range().Ptr(),
			}}
		}
		rawStr := strings.TrimSpace(val.AsString())
		if _, vDiags := hclsyntax.ParseExpression([]byte(rawStr), rng.Filename, hcl.InitialPos); vDiags.HasErrors() {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Invalid raw() HCL expression",
				Detail:   fmt.Sprintf("`%s()` string %q is not a valid HCL expression: %s", site.call.Name, rawStr, vDiags.Error()),
				Subject:  site.call.Args[0].Range().Ptr(),
			}}
		}
		return []byte(rawStr), nil

	case "current":
		if len(site.call.Args) != 0 {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "Invalid current() call",
				Detail:   fmt.Sprintf("`%s()` takes no arguments.", site.call.Name),
				Subject:  &rng,
			}}
		}
		if len(currentExpr) == 0 {
			return nil, hcl.Diagnostics{{
				Severity: hcl.DiagError,
				Summary:  "current() not available here",
				Detail:   "`current()` can only be used inside `set` or `patch_object.set` when the target attribute or key already exists.",
				Subject:  &rng,
			}}
		}
		return bytes.TrimSpace(currentExpr), nil
	}
	return nil, nil
}

// formatForQuotedTemplate formats a primitive cty.Value for direct insertion inside a quoted HCL string.
func formatForQuotedTemplate(val cty.Value) ([]byte, bool) {
	if val.IsNull() || !val.IsKnown() {
		return nil, false
	}
	switch val.Type() {
	case cty.String:
		lit := hclwrite.TokensForValue(val).Bytes()
		if len(lit) >= 2 && lit[0] == '"' && lit[len(lit)-1] == '"' {
			return lit[1 : len(lit)-1], true
		}
		return nil, false
	case cty.Number:
		return []byte(val.AsBigFloat().Text('f', -1)), true
	case cty.Bool:
		if val.True() {
			return []byte("true"), true
		}
		return []byte("false"), true
	default:
		return nil, false
	}
}

// dedentBody removes common leading indentation and leading/trailing blank lines from a body template.
func dedentBody(src []byte) []byte {
	s := strings.ReplaceAll(string(src), "\r\n", "\n")
	lines := strings.Split(s, "\n")

	// Trim leading and trailing blank lines.
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}

	minIndent := -1
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := 0
		for indent < len(line) && (line[indent] == ' ' || line[indent] == '\t') {
			indent++
		}
		if minIndent == -1 || indent < minIndent {
			minIndent = indent
		}
	}
	if minIndent > 0 {
		for i, line := range lines {
			if len(line) >= minIndent {
				lines[i] = line[minIndent:]
			} else {
				lines[i] = strings.TrimSpace(line)
			}
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}
