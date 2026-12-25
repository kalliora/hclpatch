package dsl

import (
	"strings"
	"testing"
)

func TestParserRejectsInvalidDocuments(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr string
	}{
		{
			name:    "root attribute rejected",
			src:     `foo = "bar"`,
			wantErr: "Unsupported root argument",
		},
		{
			name:    "duplicate patch block",
			src:     "patch {}\npatch {}",
			wantErr: "Duplicate patch block",
		},
		{
			name:    "duplicate param",
			src:     "param \"a\" {}\nparam \"a\" {}",
			wantErr: "Duplicate param",
		},
		{
			name:    "set both value and expr",
			src:     "set \"a\" {\n  value = 1\n  expr = 2\n}",
			wantErr: "Conflicting value and expr",
		},
		{
			name:    "set missing value and expr",
			src:     `set "a" {}`,
			wantErr: "Missing value or expr",
		},
		{
			name:    "select missing type",
			src:     `select {}`,
			wantErr: "Missing block type selector",
		},
		{
			name:    "expect exact with min",
			src:     "select \"a\" {\n  expect {\n    exact = 1\n    min = 0\n  }\n}",
			wantErr: "Conflicting expect constraints",
		},
		{
			name:    "rename missing to",
			src:     `rename "a" {}`,
			wantErr: "Missing required argument",
		},
		{
			name:    "rename_block missing target",
			src:     `rename_block "resource" "a" "b" {}`,
			wantErr: "Missing rename target",
		},
		{
			name:    "unknown block type",
			src:     `bogus {}`,
			wantErr: "Unsupported block type",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := Parse([]byte(tc.src), "bad.hclpatch")
			if !diags.HasErrors() {
				t.Fatalf("expected error containing %q, got no errors", tc.wantErr)
			}
			if !strings.Contains(diags.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got: %s", tc.wantErr, diags.Error())
			}
		})
	}
}
