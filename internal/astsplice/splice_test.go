package astsplice

import (
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"
)

func TestObjectEditorMultilinePreservesComments(t *testing.T) {
	src := `{
  # Primary name tag
  Name = "web" # inline comment
  Env  = "dev"
  "kubernetes.io/cluster/main" = "owned"
}`
	ed, err := NewObjectEditor([]byte(src), "test.tf", "  ")
	if err != nil {
		t.Fatal(err)
	}

	// Update existing key preserving inline comment.
	action, changed, err := ed.Set("Name", []byte(`"web-prod"`), "upsert")
	if err != nil || !changed || action != "updated" {
		t.Fatalf("Set Name: action=%q changed=%v err=%v", action, changed, err)
	}
	if !strings.Contains(string(ed.Bytes()), `Name = "web-prod" # inline comment`) {
		t.Fatalf("inline comment lost:\n%s", ed.Bytes())
	}

	// create_only on existing key is a no-op.
	if _, changed, err := ed.Set("Env", []byte(`"prod"`), "create_only"); err != nil || changed {
		t.Fatalf("expected create_only no-op, got changed=%v err=%v", changed, err)
	}

	// Add quoted key with special chars.
	action, changed, err = ed.Set("cost.center/team", []byte(`"platform"`), "upsert")
	if err != nil || !changed || action != "created" {
		t.Fatalf("Set special key: action=%q changed=%v err=%v", action, changed, err)
	}
	if !strings.Contains(string(ed.Bytes()), `"cost.center/team" = "platform"`) {
		t.Fatalf("expected quoted key:\n%s", ed.Bytes())
	}

	// Rename existing key.
	if changed, err := ed.Rename("Env", "Environment"); err != nil || !changed {
		t.Fatalf("Rename Env: changed=%v err=%v", changed, err)
	}

	// Remove quoted key.
	if changed, err := ed.Remove("kubernetes.io/cluster/main"); err != nil || !changed {
		t.Fatalf("Remove k8s key: changed=%v err=%v", changed, err)
	}
	if strings.Contains(string(ed.Bytes()), "kubernetes.io") {
		t.Fatalf("expected key removed:\n%s", ed.Bytes())
	}

	// Idempotent re-set returns changed == false.
	if _, changed, err := ed.Set("Name", []byte(`"web-prod"`), "upsert"); err != nil || changed {
		t.Fatalf("expected idempotent no-op, got changed=%v err=%v", changed, err)
	}
}

func TestObjectEditorSingleLineAndEmpty(t *testing.T) {
	ed, err := NewObjectEditor([]byte(`{ A = 1 }`), "test.tf", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := ed.Set("B", []byte(`2`), "upsert"); err != nil || !changed {
		t.Fatalf("Set B failed: changed=%v err=%v", changed, err)
	}
	if got := string(ed.Bytes()); got != `{ A = 1, B = 2 }` {
		t.Fatalf("got %q, want %q", got, `{ A = 1, B = 2 }`)
	}
	if changed, err := ed.Remove("A"); err != nil || !changed {
		t.Fatalf("Remove A failed: %v", err)
	}
	if got := string(ed.Bytes()); got != `{ B = 2 }` {
		t.Fatalf("got %q, want %q", got, `{ B = 2 }`)
	}
}

func TestListEditorOperations(t *testing.T) {
	src := `[
  "10.0.0.0/8", # internal
  "0.0.0.0/0",
]`
	ed, err := NewListEditor([]byte(src), "test.tf", "    ")
	if err != nil {
		t.Fatal(err)
	}

	// Append unique (new)
	changed, err := ed.Append([]byte(`"192.168.1.0/24"`), true, cty.StringVal("192.168.1.0/24"))
	if err != nil || !changed {
		t.Fatalf("Append failed: changed=%v err=%v", changed, err)
	}
	// Append unique (duplicate -> no-op)
	changed, err = ed.Append([]byte(`"192.168.1.0/24"`), true, cty.StringVal("192.168.1.0/24"))
	if err != nil || changed {
		t.Fatalf("expected duplicate append to be no-op: changed=%v err=%v", changed, err)
	}
	// Remove 0.0.0.0/0
	changed, err = ed.Remove(cty.StringVal("0.0.0.0/0"), []byte(`"0.0.0.0/0"`))
	if err != nil || !changed {
		t.Fatalf("Remove failed: changed=%v err=%v", changed, err)
	}
	// Replace 10.0.0.0/8
	changed, err = ed.Replace(cty.StringVal("10.0.0.0/8"), []byte(`"10.0.0.0/8"`), []byte(`"10.1.0.0/16"`))
	if err != nil || !changed {
		t.Fatalf("Replace failed: changed=%v err=%v", changed, err)
	}
	out := string(ed.Bytes())
	if !strings.Contains(out, `"10.1.0.0/16", # internal`) {
		t.Fatalf("expected inline comment preserved:\n%s", out)
	}
	if strings.Contains(out, "0.0.0.0/0") {
		t.Fatalf("expected 0.0.0.0/0 removed:\n%s", out)
	}
	if !strings.Contains(out, `"192.168.1.0/24"`) {
		t.Fatalf("expected appended cidr:\n%s", out)
	}

	// Prepend on single-line expression list (like ignore_changes)
	ed2, err := NewListEditor([]byte(`[tags]`), "test.tf", "    ")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := ed2.Prepend([]byte(`ami`), true, cty.NilVal); err != nil || !changed {
		t.Fatalf("Prepend failed: %v", err)
	}
	if got := string(ed2.Bytes()); got != `[ami, tags]` {
		t.Fatalf("got %q, want %q", got, `[ami, tags]`)
	}
	if changed, err := ed2.Append([]byte(`ami`), true, cty.NilVal); err != nil || changed {
		t.Fatalf("expected unique expr append to be no-op, got changed=%v err=%v", changed, err)
	}
}
