package hclpatch

import (
	"fmt"
	"reflect"
	"sort"

	"github.com/hashicorp/hcl/v2"
	"github.com/kalliora/hclpatch/internal/dsl"
	"github.com/kalliora/hclpatch/internal/eval"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/convert"
	"github.com/zclconf/go-cty/cty/gocty"
)

// GoToCty converts an arbitrary Go value into a cty.Value suitable for WithCtyParams.
func GoToCty(v any) (cty.Value, error) {
	if v == nil {
		return cty.NullVal(cty.DynamicPseudoType), nil
	}
	if cv, ok := v.(cty.Value); ok {
		return cv, nil
	}

	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		return cty.StringVal(rv.String()), nil
	case reflect.Bool:
		return cty.BoolVal(rv.Bool()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return cty.NumberIntVal(rv.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return cty.NumberUIntVal(rv.Uint()), nil
	case reflect.Float32, reflect.Float64:
		return cty.NumberFloatVal(rv.Float()), nil
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return cty.NullVal(cty.DynamicPseudoType), nil
		}
		n := rv.Len()
		if n == 0 {
			return cty.EmptyTupleVal, nil
		}
		elems := make([]cty.Value, n)
		for i := 0; i < n; i++ {
			ev, err := GoToCty(rv.Index(i).Interface())
			if err != nil {
				return cty.NilVal, fmt.Errorf("index %d: %w", i, err)
			}
			elems[i] = ev
		}
		return cty.TupleVal(elems), nil
	case reflect.Map:
		if rv.IsNil() {
			return cty.NullVal(cty.DynamicPseudoType), nil
		}
		if rv.Type().Key().Kind() != reflect.String {
			return cty.NilVal, fmt.Errorf("map key type must be string, got %s", rv.Type().Key())
		}
		if rv.Len() == 0 {
			return cty.EmptyObjectVal, nil
		}
		obj := make(map[string]cty.Value, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			k := iter.Key().String()
			ev, err := GoToCty(iter.Value().Interface())
			if err != nil {
				return cty.NilVal, fmt.Errorf("key %q: %w", k, err)
			}
			obj[k] = ev
		}
		return cty.ObjectVal(obj), nil
	case reflect.Pointer:
		if rv.IsNil() {
			return cty.NullVal(cty.DynamicPseudoType), nil
		}
		return GoToCty(rv.Elem().Interface())
	default:
		ty, err := gocty.ImpliedType(v)
		if err != nil {
			return cty.NilVal, fmt.Errorf("unsupported parameter value type %T: %w", v, err)
		}
		return gocty.ToCtyValue(v, ty)
	}
}

func bindParamsAndLocals(
	doc *dsl.Document,
	parentCtx *hcl.EvalContext,
	provided map[string]cty.Value,
) (map[string]cty.Value, map[string]cty.Value, hcl.Diagnostics) {
	var diags hcl.Diagnostics

	declared := make(map[string]*dsl.Param, len(doc.Params))
	for _, p := range doc.Params {
		declared[p.Name] = p
	}

	// Reject undeclared parameters so callers catch typos early.
	if len(provided) > 0 {
		var unknown []string
		for k := range provided {
			if _, ok := declared[k]; !ok {
				unknown = append(unknown, k)
			}
		}
		sort.Strings(unknown)
		for _, k := range unknown {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Unknown parameter",
				Detail:   fmt.Sprintf("Parameter %q is not declared by patch %q.", k, doc.Filename),
			})
		}
	}

	baseCtx := eval.NewContext(parentCtx, nil, nil, nil, nil)
	bound := make(map[string]cty.Value, len(doc.Params))

	for _, p := range doc.Params {
		val, ok := provided[p.Name]
		if !ok {
			if p.Default == nil {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Missing required parameter",
					Detail:   fmt.Sprintf("Required parameter %q was not provided.", p.Name),
					Subject:  &p.Range,
				})
				continue
			}
			dv, dDiags := p.Default.Value(baseCtx)
			diags = append(diags, dDiags...)
			if dDiags.HasErrors() {
				continue
			}
			val = dv
		}

		if p.HasType {
			converted, err := convert.Convert(val, p.Type)
			if err != nil {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid parameter type",
					Detail:   fmt.Sprintf("Parameter %q: %s.", p.Name, err.Error()),
					Subject:  &p.TypeRange,
				})
				continue
			}
			val = converted
		}

		bound[p.Name] = val
	}

	if diags.HasErrors() {
		return nil, nil, diags
	}

	// Run parameter validations with all bound params in scope.
	valCtx := eval.NewContext(parentCtx, bound, nil, nil, nil)
	for _, p := range doc.Params {
		for _, v := range p.Validations {
			res, vDiags := v.Condition.Value(valCtx)
			diags = append(diags, vDiags...)
			if vDiags.HasErrors() {
				continue
			}
			if res.IsNull() || !res.IsKnown() || res.Type() != cty.Bool {
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Invalid validation condition",
					Detail:   fmt.Sprintf("Validation condition for parameter %q must evaluate to a boolean.", p.Name),
					Subject:  v.Condition.Range().Ptr(),
				})
				continue
			}
			if !res.True() {
				msg := fmt.Sprintf("Validation failed for parameter %q.", p.Name)
				if mv, md := v.ErrorMessage.Value(valCtx); !md.HasErrors() && !mv.IsNull() && mv.Type() == cty.String {
					msg = mv.AsString()
				}
				diags = append(diags, &hcl.Diagnostic{
					Severity: hcl.DiagError,
					Summary:  "Parameter validation failed",
					Detail:   msg,
					Subject:  &v.Range,
				})
			}
		}
	}

	if diags.HasErrors() {
		return nil, nil, diags
	}

	// Evaluate locals resolving inter-local references via iterative fixed-point pass.
	locals, lDiags := evalLocals(doc.Locals, parentCtx, bound)
	diags = append(diags, lDiags...)
	if diags.HasErrors() {
		return nil, nil, diags
	}

	return bound, locals, diags
}

func evalLocals(
	decls []*dsl.Local,
	parentCtx *hcl.EvalContext,
	params map[string]cty.Value,
) (map[string]cty.Value, hcl.Diagnostics) {
	if len(decls) == 0 {
		return map[string]cty.Value{}, nil
	}

	byName := make(map[string]*dsl.Local, len(decls))
	for _, l := range decls {
		byName[l.Name] = l
	}

	resolved := make(map[string]cty.Value, len(decls))
	visiting := make(map[string]bool)
	var diags hcl.Diagnostics

	var resolve func(name string) bool
	resolve = func(name string) bool {
		if _, done := resolved[name]; done {
			return true
		}
		l := byName[name]
		if visiting[name] {
			diags = append(diags, &hcl.Diagnostic{
				Severity: hcl.DiagError,
				Summary:  "Cyclic local dependency",
				Detail:   fmt.Sprintf("Local %q depends on itself in a cycle.", name),
				Subject:  &l.Range,
			})
			return false
		}
		visiting[name] = true
		defer delete(visiting, name)

		// Resolve any referenced local.* first.
		for _, trav := range l.Expr.Variables() {
			if len(trav) >= 2 && trav.RootName() == "local" {
				if attr, ok := trav[1].(hcl.TraverseAttr); ok {
					if _, exists := byName[attr.Name]; exists {
						if !resolve(attr.Name) {
							return false
						}
					}
				}
			}
		}

		ctx := eval.NewContext(parentCtx, params, resolved, nil, nil)
		val, d := l.Expr.Value(ctx)
		diags = append(diags, d...)
		if d.HasErrors() {
			return false
		}
		resolved[name] = val
		return true
	}

	for _, l := range decls {
		resolve(l.Name)
	}
	return resolved, diags
}
