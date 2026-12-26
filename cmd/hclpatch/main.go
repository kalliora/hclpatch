package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/kalliora/hclpatch"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

type paramFlag []string

func (p *paramFlag) String() string { return strings.Join(*p, ",") }
func (p *paramFlag) Set(val string) error {
	*p = append(*p, val)
	return nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hclpatch", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var (
		patchPath  string
		targetPath string
		outPath    string
		inPlace    bool
		showDiff   bool
		checkOnly  bool
		strictFmt  bool
		paramsJSON string
		paramFlags paramFlag
	)

	fs.StringVar(&patchPath, "patch", "", "Path to the HCL patch file (required)")
	fs.StringVar(&targetPath, "target", "", "Path to the target HCL file (reads stdin if omitted)")
	fs.StringVar(&outPath, "out", "", "Write patched output to file (defaults to stdout)")
	fs.BoolVar(&inPlace, "in-place", false, "Overwrite target file in place")
	fs.BoolVar(&showDiff, "diff", false, "Print unified diff instead of full output")
	fs.BoolVar(&checkOnly, "check", false, "Exit with code 2 if patch would make changes (no writes)")
	fs.BoolVar(&strictFmt, "format", false, "Run full hclwrite.Format on output")
	fs.StringVar(&paramsJSON, "params-json", "", "JSON object of input parameters (or @path/to/file.json)")
	fs.Var(&paramFlags, "param", "Input parameter in key=value form (repeatable; value parsed as HCL literal if valid, else string)")

	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "Usage: hclpatch -patch <file> [-target <file>] [flags]\n\nFlags:\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return 1
	}
	if patchPath == "" {
		_, _ = fmt.Fprintln(stderr, "error: -patch is required")
		fs.Usage()
		return 1
	}
	if inPlace && targetPath == "" {
		_, _ = fmt.Fprintln(stderr, "error: -in-place requires -target")
		return 1
	}
	if inPlace && outPath != "" {
		_, _ = fmt.Fprintln(stderr, "error: -in-place and -out are mutually exclusive")
		return 1
	}

	patch, diags := hclpatch.ParseFile(patchPath)
	if diags.HasErrors() {
		printDiags(stderr, diags)
		return 1
	}

	var (
		targetBytes []byte
		filename    = "<stdin>"
		err         error
	)
	if targetPath != "" {
		filename = targetPath
		targetBytes, err = os.ReadFile(targetPath)
	} else {
		targetBytes, err = io.ReadAll(stdin)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error reading target: %v\n", err)
		return 1
	}

	ctyParams, err := parseCLIParams(paramsJSON, paramFlags)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error parsing params: %v\n", err)
		return 1
	}

	opts := []hclpatch.ApplyOption{
		hclpatch.WithCtyParams(ctyParams),
	}
	if strictFmt {
		opts = append(opts, hclpatch.WithStrictFormatting(true))
	}

	res, diags := patch.Apply(targetBytes, filename, opts...)
	if diags.HasErrors() {
		printDiags(stderr, diags)
		return 1
	}

	if checkOnly {
		if showDiff && res.Changed {
			_, _ = fmt.Fprint(stdout, res.Diff(targetBytes, filename))
		}
		if res.Changed {
			return 2
		}
		return 0
	}

	if showDiff {
		_, _ = fmt.Fprint(stdout, res.Diff(targetBytes, filename))
		return 0
	}

	if inPlace {
		if res.Changed {
			if err := os.WriteFile(targetPath, res.Bytes, 0o644); err != nil {
				_, _ = fmt.Fprintf(stderr, "error writing %s: %v\n", targetPath, err)
				return 1
			}
		}
		return 0
	}

	if outPath != "" {
		if err := os.WriteFile(outPath, res.Bytes, 0o644); err != nil {
			_, _ = fmt.Fprintf(stderr, "error writing %s: %v\n", outPath, err)
			return 1
		}
		return 0
	}

	_, err = stdout.Write(res.Bytes)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "error writing stdout: %v\n", err)
		return 1
	}
	return 0
}

func parseCLIParams(jsonArg string, kvs []string) (map[string]cty.Value, error) {
	out := make(map[string]cty.Value)

	if jsonArg != "" {
		raw := []byte(jsonArg)
		if strings.HasPrefix(jsonArg, "@") {
			var err error
			raw, err = os.ReadFile(strings.TrimPrefix(jsonArg, "@"))
			if err != nil {
				return nil, fmt.Errorf("read params-json file: %w", err)
			}
		}
		var rawMap map[string]json.RawMessage
		if err := json.Unmarshal(raw, &rawMap); err != nil {
			return nil, fmt.Errorf("decode params-json: %w", err)
		}
		for k, v := range rawMap {
			ty, err := ctyjson.ImpliedType(v)
			if err != nil {
				return nil, fmt.Errorf("param %q: %w", k, err)
			}
			cv, err := ctyjson.Unmarshal(v, ty)
			if err != nil {
				return nil, fmt.Errorf("param %q: %w", k, err)
			}
			out[k] = cv
		}
	}

	for _, kv := range kvs {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("invalid -param %q (expected key=value)", kv)
		}
		k := kv[:eq]
		vStr := kv[eq+1:]
		out[k] = parseParamValue(vStr)
	}

	return out, nil
}

// parseParamValue parses HCL literals (bools, numbers, lists, objects, quoted strings)
// and falls back to a plain string for bare words like `prod` or `us-east-1`.
func parseParamValue(s string) cty.Value {
	expr, diags := hclsyntax.ParseExpression([]byte(s), "<param>", hcl.InitialPos)
	if !diags.HasErrors() {
		if val, vDiags := expr.Value(nil); !vDiags.HasErrors() && val.IsKnown() {
			return val
		}
	}
	return cty.StringVal(s)
}

func printDiags(w io.Writer, diags hcl.Diagnostics) {
	for _, d := range diags {
		if d.Subject != nil {
			_, _ = fmt.Fprintf(w, "%s: %s: %s\n", d.Subject.String(), d.Summary, d.Detail)
		} else {
			_, _ = fmt.Fprintf(w, "%s: %s\n", d.Summary, d.Detail)
		}
	}
}
