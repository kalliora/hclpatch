package eval

import (
	"fmt"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/kalliora/hclpatch/internal/selector"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

// TargetScope represents the target HCL body currently in focus during patch execution.
type TargetScope struct {
	Body      *hclsyntax.Body
	Src       []byte
	BlockType string
	Labels    []string
}

// NewContext creates an hcl.EvalContext combining optional parent context, stdlib functions,
// patch params/locals, optional `each` variable, and target-inspection functions.
func NewContext(
	parent *hcl.EvalContext,
	params map[string]cty.Value,
	locals map[string]cty.Value,
	eachVal *cty.Value,
	scope *TargetScope,
) *hcl.EvalContext {
	vars := make(map[string]cty.Value)
	funcs := StdlibFunctions()

	if parent != nil {
		for k, v := range parent.Variables {
			vars[k] = v
		}
		for k, f := range parent.Functions {
			funcs[k] = f
		}
	}

	if params != nil {
		vars["param"] = cty.ObjectVal(params)
	} else {
		vars["param"] = cty.EmptyObjectVal
	}
	if locals != nil {
		vars["local"] = cty.ObjectVal(locals)
	} else {
		vars["local"] = cty.EmptyObjectVal
	}
	if eachVal != nil {
		vars["each"] = *eachVal
	}

	if scope != nil {
		for name, fn := range targetFunctions(scope) {
			funcs[name] = fn
		}
	}

	return &hcl.EvalContext{
		Variables: vars,
		Functions: funcs,
	}
}

func targetFunctions(scope *TargetScope) map[string]function.Function {
	return map[string]function.Function{
		"block_type": function.New(&function.Spec{
			Type: function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				return cty.StringVal(scope.BlockType), nil
			},
		}),
		"labels": function.New(&function.Spec{
			Type: function.StaticReturnType(cty.List(cty.String)),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				if len(scope.Labels) == 0 {
					return cty.ListValEmpty(cty.String), nil
				}
				vals := make([]cty.Value, len(scope.Labels))
				for i, l := range scope.Labels {
					vals[i] = cty.StringVal(l)
				}
				return cty.ListVal(vals), nil
			},
		}),
		"label": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "index", Type: cty.Number},
			},
			Type: function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				bf := args[0].AsBigFloat()
				idx, acc := bf.Int64()
				if acc != 0 || idx < 0 || int(idx) >= len(scope.Labels) {
					return cty.NilVal, fmt.Errorf("label index %s out of range (block has %d labels)", bf.Text('f', -1), len(scope.Labels))
				}
				return cty.StringVal(scope.Labels[idx]), nil
			},
		}),
		"has_attr": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "name", Type: cty.String},
			},
			Type: function.StaticReturnType(cty.Bool),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				if scope.Body == nil {
					return cty.False, nil
				}
				_, ok := scope.Body.Attributes[args[0].AsString()]
				return cty.BoolVal(ok), nil
			},
		}),
		"attr_raw": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "name", Type: cty.String},
			},
			Type: function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				if scope.Body == nil {
					return cty.StringVal(""), nil
				}
				attr, ok := scope.Body.Attributes[args[0].AsString()]
				if !ok {
					return cty.StringVal(""), nil
				}
				rng := attr.Expr.Range()
				if rng.Start.Byte < 0 || rng.End.Byte > len(scope.Src) || rng.Start.Byte > rng.End.Byte {
					return cty.StringVal(""), nil
				}
				return cty.StringVal(strings.TrimSpace(string(scope.Src[rng.Start.Byte:rng.End.Byte]))), nil
			},
		}),
		"attr_value": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "name", Type: cty.String},
			},
			Type: function.StaticReturnType(cty.DynamicPseudoType),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				if scope.Body == nil {
					return cty.NullVal(cty.DynamicPseudoType), nil
				}
				attr, ok := scope.Body.Attributes[args[0].AsString()]
				if !ok {
					return cty.NullVal(cty.DynamicPseudoType), nil
				}
				val, diags := attr.Expr.Value(nil)
				if diags.HasErrors() || !val.IsKnown() {
					return cty.NullVal(cty.DynamicPseudoType), nil
				}
				return val, nil
			},
		}),
		"attr_kind": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "name", Type: cty.String},
			},
			Type: function.StaticReturnType(cty.String),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				if scope.Body == nil {
					return cty.StringVal("missing"), nil
				}
				attr, ok := scope.Body.Attributes[args[0].AsString()]
				if !ok {
					return cty.StringVal("missing"), nil
				}
				return cty.StringVal(ExprKind(attr.Expr)), nil
			},
		}),
		"has_block": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "type", Type: cty.String},
			},
			VarParam: &function.Parameter{
				Name: "labels",
				Type: cty.String,
			},
			Type: function.StaticReturnType(cty.Bool),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				n, err := countMatchingBlocks(scope.Body, args)
				if err != nil {
					return cty.NilVal, err
				}
				return cty.BoolVal(n > 0), nil
			},
		}),
		"count_blocks": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "type", Type: cty.String},
			},
			VarParam: &function.Parameter{
				Name: "labels",
				Type: cty.String,
			},
			Type: function.StaticReturnType(cty.Number),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				n, err := countMatchingBlocks(scope.Body, args)
				if err != nil {
					return cty.NilVal, err
				}
				return cty.NumberIntVal(int64(n)), nil
			},
		}),
		"object_has_key": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "attr", Type: cty.String},
				{Name: "key", Type: cty.String},
			},
			Type: function.StaticReturnType(cty.Bool),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				if scope.Body == nil {
					return cty.False, nil
				}
				attr, ok := scope.Body.Attributes[args[0].AsString()]
				if !ok {
					return cty.False, nil
				}
				obj, ok := attr.Expr.(*hclsyntax.ObjectConsExpr)
				if !ok {
					return cty.False, nil
				}
				want := args[1].AsString()
				for _, item := range obj.Items {
					if key, ok := ExtractObjectKey(item.KeyExpr); ok && key == want {
						return cty.True, nil
					}
				}
				return cty.False, nil
			},
		}),
		"list_contains": function.New(&function.Spec{
			Params: []function.Parameter{
				{Name: "attr", Type: cty.String},
				{Name: "val", Type: cty.DynamicPseudoType},
			},
			Type: function.StaticReturnType(cty.Bool),
			Impl: func(args []cty.Value, retType cty.Type) (cty.Value, error) {
				if scope.Body == nil {
					return cty.False, nil
				}
				attr, ok := scope.Body.Attributes[args[0].AsString()]
				if !ok {
					return cty.False, nil
				}
				tup, ok := attr.Expr.(*hclsyntax.TupleConsExpr)
				if !ok {
					return cty.False, nil
				}
				want := args[1]
				for _, elem := range tup.Exprs {
					val, diags := elem.Value(nil)
					if !diags.HasErrors() && val.IsKnown() && want.IsKnown() {
						if val.RawEquals(want) {
							return cty.True, nil
						}
					}
					// Also compare raw expression string when want is a string
					if want.Type() == cty.String && !want.IsNull() {
						rng := elem.Range()
						if rng.Start.Byte >= 0 && rng.End.Byte <= len(scope.Src) {
							raw := strings.TrimSpace(string(scope.Src[rng.Start.Byte:rng.End.Byte]))
							if raw == strings.TrimSpace(want.AsString()) {
								return cty.True, nil
							}
						}
					}
				}
				return cty.False, nil
			},
		}),
	}
}

func countMatchingBlocks(body *hclsyntax.Body, args []cty.Value) (int, error) {
	if body == nil {
		return 0, nil
	}
	spec := selector.Spec{
		Type:   args[0].AsString(),
		Labels: make([]string, len(args)-1),
	}
	for i := 1; i < len(args); i++ {
		spec.Labels[i-1] = args[i].AsString()
	}
	count := 0
	for _, blk := range body.Blocks {
		ok, err := spec.Match(blk.Type, blk.Labels)
		if err != nil {
			return 0, err
		}
		if ok {
			count++
		}
	}
	return count, nil
}

// ExprKind classifies an hclsyntax.Expression into a simple string category.
func ExprKind(expr hclsyntax.Expression) string {
	switch e := expr.(type) {
	case *hclsyntax.LiteralValueExpr:
		return "literal"
	case *hclsyntax.TemplateExpr:
		if e.IsStringLiteral() {
			return "literal"
		}
		return "template"
	case *hclsyntax.TemplateWrapExpr:
		return ExprKind(e.Wrapped)
	case *hclsyntax.ParenthesesExpr:
		return ExprKind(e.Expression)
	case *hclsyntax.ObjectConsExpr:
		return "object"
	case *hclsyntax.TupleConsExpr:
		return "tuple"
	case *hclsyntax.ScopeTraversalExpr:
		return "traversal"
	case *hclsyntax.RelativeTraversalExpr:
		return "traversal"
	case *hclsyntax.FunctionCallExpr:
		return "function"
	case *hclsyntax.ConditionalExpr:
		return "conditional"
	case *hclsyntax.ForExpr:
		return "for"
	default:
		return "other"
	}
}

// ExtractObjectKey extracts the static string key of an HCL object item key expression.
func ExtractObjectKey(keyExpr hclsyntax.Expression) (string, bool) {
	if wrap, ok := keyExpr.(*hclsyntax.ObjectConsKeyExpr); ok {
		keyExpr = wrap.Wrapped
		// Bare identifier keys like `Env = "prod"` are ScopeTraversalExpr with 1 root step.
		if !wrap.ForceNonLiteral {
			if trav, ok := keyExpr.(*hclsyntax.ScopeTraversalExpr); ok && len(trav.Traversal) == 1 {
				if root, ok := trav.Traversal[0].(hcl.TraverseRoot); ok {
					return root.Name, true
				}
			}
		}
	}
	val, diags := keyExpr.Value(nil)
	if diags.HasErrors() || val.IsNull() || !val.IsKnown() || val.Type() != cty.String {
		return "", false
	}
	return val.AsString(), true
}
