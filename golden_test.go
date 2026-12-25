package hclpatch_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kalliora/hclpatch"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

func TestGoldenFixtures(t *testing.T) {
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatalf("read testdata: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("no golden fixtures found in testdata/")
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join("testdata", name)
			patchBytes, err := os.ReadFile(filepath.Join(dir, "patch.hcl"))
			if err != nil {
				t.Fatalf("read patch.hcl: %v", err)
			}
			inputBytes, err := os.ReadFile(filepath.Join(dir, "input.hcl"))
			if err != nil {
				t.Fatalf("read input.hcl: %v", err)
			}
			expectedBytes, err := os.ReadFile(filepath.Join(dir, "expected.hcl"))
			if err != nil {
				t.Fatalf("read expected.hcl: %v", err)
			}

			params := make(map[string]cty.Value)
			if pBytes, err := os.ReadFile(filepath.Join(dir, "params.json")); err == nil {
				var raw map[string]json.RawMessage
				if err := json.Unmarshal(pBytes, &raw); err != nil {
					t.Fatalf("decode params.json: %v", err)
				}
				for k, v := range raw {
					ty, err := ctyjson.ImpliedType(v)
					if err != nil {
						t.Fatalf("param %q implied type: %v", k, err)
					}
					cv, err := ctyjson.Unmarshal(v, ty)
					if err != nil {
						t.Fatalf("param %q unmarshal: %v", k, err)
					}
					params[k] = cv
				}
			}

			patch, diags := hclpatch.Parse(patchBytes, filepath.Join(dir, "patch.hcl"))
			if diags.HasErrors() {
				t.Fatalf("Parse: %s", diags.Error())
			}

			opts := []hclpatch.ApplyOption{hclpatch.WithCtyParams(params)}
			res, diags := patch.Apply(inputBytes, "input.hcl", opts...)
			if diags.HasErrors() {
				t.Fatalf("Apply: %s", diags.Error())
			}

			gotNorm := normalizeLF(string(res.Bytes))
			wantNorm := normalizeLF(string(expectedBytes))
			if gotNorm != wantNorm {
				t.Fatalf("output mismatch for %s:\n--- got ---\n%s\n--- want ---\n%s\n--- diff ---\n%s",
					name, gotNorm, wantNorm, res.Diff(expectedBytes, "expected.hcl"))
			}

			// Verify every golden fixture is strictly idempotent on a second run.
			assertIdempotent(t, patch, res, opts...)
		})
	}
}

func normalizeLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}
