package hclpatch_test

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/kalliora/hclpatch"
	"github.com/zclconf/go-cty/cty"
)

func mustParse(t *testing.T, src string) *hclpatch.Patch {
	t.Helper()
	p, diags := hclpatch.Parse([]byte(src), "test.hclpatch")
	if diags.HasErrors() {
		t.Fatalf("Parse failed: %s", diags.Error())
	}
	return p
}

func mustApply(t *testing.T, p *hclpatch.Patch, target string, opts ...hclpatch.ApplyOption) *hclpatch.Result {
	t.Helper()
	res, diags := p.Apply([]byte(target), "target.tf", opts...)
	if diags.HasErrors() {
		t.Fatalf("Apply failed: %s", diags.Error())
	}
	return res
}

func assertIdempotent(t *testing.T, p *hclpatch.Patch, first *hclpatch.Result, opts ...hclpatch.ApplyOption) {
	t.Helper()
	second, diags := p.Apply(first.Bytes, "target.tf", opts...)
	if diags.HasErrors() {
		t.Fatalf("second Apply failed: %s", diags.Error())
	}
	if second.Changed {
		t.Fatalf("patch is not idempotent!\ndiff:\n%s", second.Diff(first.Bytes, "target.tf"))
	}
	if !bytes.Equal(first.Bytes, second.Bytes) {
		t.Fatalf("second Apply output differs from first")
	}
}

func TestParamsValidationAndLocals(t *testing.T) {
	p := mustParse(t, `
patch {
  name        = "param-test"
  description = "Tests params and locals"
  version     = "1.0"
}

param "env" {
  type        = string
  description = "Environment"
  validation {
    condition     = contains(["dev", "staging", "prod"], param.env)
    error_message = "env must be dev, staging, or prod"
  }
}

param "ports" {
  type    = list(number)
  default = [80, 443]
}

locals {
  full_name = "${local.prefix}-${param.env}"
  prefix    = "svc"
}

set "service_name" { value = local.full_name }
set "ports"        { value = param.ports }
set "nullable"     { value = null }
`)

	if p.Meta().Name != "param-test" || len(p.Params()) != 2 {
		t.Fatalf("unexpected meta/params: %+v %+v", p.Meta(), p.Params())
	}

	// Missing required param fails.
	if _, diags := p.Apply([]byte(""), "a.hcl"); !diags.HasErrors() {
		t.Fatalf("expected error for missing required param")
	}
	// Unknown param fails.
	if _, diags := p.Apply([]byte(""), "a.hcl", hclpatch.WithParams(map[string]any{"env": "prod", "typo": 1})); !diags.HasErrors() {
		t.Fatalf("expected error for unknown param")
	}
	// Validation failure.
	if _, diags := p.Apply([]byte(""), "a.hcl", hclpatch.WithParams(map[string]any{"env": "qa"})); !diags.HasErrors() || !strings.Contains(diags.Error(), "env must be dev, staging, or prod") {
		t.Fatalf("expected validation error, got: %v", diags)
	}
	// Type mismatch fails.
	if _, diags := p.Apply([]byte(""), "a.hcl", hclpatch.WithParams(map[string]any{"env": "prod", "ports": "not-a-list"})); !diags.HasErrors() {
		t.Fatalf("expected type mismatch error")
	}

	// Valid run (also verifies literal null is emitted, not deleted!).
	res := mustApply(t, p, "", hclpatch.WithParams(map[string]any{"env": "prod"}))
	out := string(res.Bytes)
	if !strings.Contains(out, `service_name = "svc-prod"`) ||
		!strings.Contains(out, `ports        = [80, 443]`) && !strings.Contains(out, `ports = [80, 443]`) ||
		!strings.Contains(out, `nullable`) || !strings.Contains(out, `null`) {
		t.Fatalf("unexpected output:\n%s", out)
	}
	assertIdempotent(t, p, res, hclpatch.WithParams(map[string]any{"env": "prod"}))
}

func TestLocalCycleDetected(t *testing.T) {
	p := mustParse(t, `
locals {
  a = local.b
  b = local.a
}
set "x" { value = local.a }
`)
	if _, diags := p.Apply([]byte(""), "a.hcl"); !diags.HasErrors() || !strings.Contains(diags.Error(), "Cyclic local") {
		t.Fatalf("expected cyclic local error, got: %v", diags)
	}
}

func TestSelectorCardinalityDefaults(t *testing.T) {
	target := `resource "aws_s3_bucket" "logs" {
  bucket = "logs"
}
`
	// Non-wildcard selector defaults to min = 1 and errors on 0 matches.
	exactMissing := mustParse(t, `
select "resource" "aws_s3_bucket" "does_not_exist" {
  set "force_destroy" { value = false }
}
`)
	if _, diags := exactMissing.Apply([]byte(target), "main.tf"); !diags.HasErrors() {
		t.Fatalf("expected non-wildcard selector with 0 matches to fail by default")
	}

	// Non-wildcard selector with expect { min = 0 } succeeds as a no-op.
	exactOptional := mustParse(t, `
select "resource" "aws_s3_bucket" "does_not_exist" {
  expect { min = 0 }
  set "force_destroy" { value = false }
}
`)
	res := mustApply(t, exactOptional, target)
	if res.Changed {
		t.Fatalf("expected no change for optional missing match")
	}

	// Wildcard selector defaults to min = 0 (succeeds on 0 matches).
	wildZero := mustParse(t, `
select "resource" "aws_instance" "*" {
  set "ebs_optimized" { value = true }
}
`)
	res = mustApply(t, wildZero, target)
	if res.Changed {
		t.Fatalf("expected no change for wildcard with 0 matches")
	}

	// Wildcard selector with expect { min = 1 } fails on 0 matches.
	wildReq := mustParse(t, `
select "resource" "aws_instance" "*" {
  expect { min = 1 }
  set "ebs_optimized" { value = true }
}
`)
	if _, diags := wildReq.Apply([]byte(target), "main.tf"); !diags.HasErrors() {
		t.Fatalf("expected wildcard with expect { min = 1 } to fail")
	}

	// Dynamic selector with exact label (no wildcards) also enforces default min = 1.
	dynExact := mustParse(t, `
param "name" { type = string }
select "resource" {
  labels = ["aws_s3_bucket", param.name]
  set "force_destroy" { value = false }
}
`)
	if _, diags := dynExact.Apply([]byte(target), "main.tf", hclpatch.WithParams(map[string]any{"name": "missing"})); !diags.HasErrors() {
		t.Fatalf("expected dynamic non-wildcard selector with 0 matches to fail")
	}
	res = mustApply(t, dynExact, target, hclpatch.WithParams(map[string]any{"name": "logs"}))
	if !strings.Contains(string(res.Bytes), `force_destroy = false`) {
		t.Fatalf("expected force_destroy set:\n%s", res.Bytes)
	}
}

func TestQuasiquoteEvalRawCurrentAndInterpolations(t *testing.T) {
	p := mustParse(t, `
param "env"   { type = string }
param "owner" { type = string }

select "resource" "aws_s3_bucket" "*" {
  expect { min = 1 }

  # Preserves target ${var.service} verbatim while splicing eval(param.env) cleanly into the quoted string.
  set "bucket" {
    expr = "${eval(param.env)}-${var.service}-${hclpatch_eval(label(1))}"
  }

  # Wraps non-object tags expression idempotently with current().
  set "tags" {
    when = has_attr("tags") && attr_kind("tags") != "object" && !strcontains(attr_raw("tags"), "ManagedBy")
    expr = merge(current(), {
      ManagedBy = eval(param.owner)
    })
  }

  # Adds sibling resource via root or nested raw() reference.
  ensure_block "logging" {
    body {
      target_bucket = raw("aws_s3_bucket.${label(1)}_logs.id")
      target_prefix = "logs/${var.account_id}/${eval(param.env)}/"
    }
  }
}
`)

	target := `resource "aws_s3_bucket" "app" {
  bucket = "old"
  tags   = var.common_tags # keep comment
}
`
	opts := []hclpatch.ApplyOption{
		hclpatch.WithParams(map[string]any{"env": "prod", "owner": "platform"}),
	}
	res := mustApply(t, p, target, opts...)
	out := string(res.Bytes)

	wants := []string{
		`bucket = "prod-${var.service}-app"`,
		`tags = merge(var.common_tags, {`,
		`ManagedBy = "platform"`,
		`# keep comment`,
		`target_bucket = aws_s3_bucket.app_logs.id`,
		`target_prefix = "logs/${var.account_id}/prod/"`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("expected %q in output:\n%s", w, out)
		}
	}
	assertIdempotent(t, p, res, opts...)
}

func TestOperationsSetRemoveRenameBlocksAndRefs(t *testing.T) {
	p := mustParse(t, `
# Rename deprecated variable & update references across the file
rename_block "variable" "old_vpc" {
  to_labels   = ["vpc_id"]
  update_refs = true
}

# Explicit reference rewrite
replace_ref {
  from = ["local", "legacy_env"]
  to   = ["local", "env"]
}

# Rename resource and update references
rename_block "resource" "aws_instance" "old_web" {
  to_labels   = ["aws_instance", "web"]
  update_refs = true
}

select "resource" "aws_instance" "web" {
  rename "deprecated_ami" {
    to = "ami"
  }
  remove "unused_flag" {}
  set "monitoring" {
    value   = true
    comment = "Enforced by ops"
  }
  add_block "ebs_block_device" {
    position = "start"
    when     = !has_block("ebs_block_device")
    body {
      device_name = "/dev/xvdf"
      encrypted   = true
    }
  }
}

remove_block "resource" "aws_instance" "legacy_*" {
  expect { exact = 1 }
}

assert {
  condition     = count_blocks("resource", "aws_instance", "*") == 1
  error_message = "Expected exactly one aws_instance remaining"
}
`)

	target := `variable "old_vpc" {
  type = string
}

resource "aws_instance" "old_web" {
  deprecated_ami = "ami-999" # pinned
  subnet_id      = var.old_vpc
  unused_flag    = true
  tags = {
    Env = local.legacy_env
  }
}

resource "aws_instance" "legacy_box" {
  ami = "ami-000"
}

output "web_id" {
  value = aws_instance.old_web.id
}
`
	res := mustApply(t, p, target)
	out := string(res.Bytes)

	wants := []string{
		`variable "vpc_id"`,
		`resource "aws_instance" "web"`,
		`ami       = "ami-999" # pinned`,
		`subnet_id = var.vpc_id`,
		`Env = local.env`,
		`# Enforced by ops`,
		`monitoring = true`,
		`device_name = "/dev/xvdf"`,
		`value = aws_instance.web.id`,
	}
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("expected %q in output:\n%s", w, out)
		}
	}
	if strings.Contains(out, "unused_flag") || strings.Contains(out, "legacy_box") {
		t.Errorf("expected removed items to be absent:\n%s", out)
	}
}

func TestForEachAndAssertAtomicity(t *testing.T) {
	p := mustParse(t, `
param "extra_attrs" {
  type = map(string)
}

select "locals" {
  set {
    for_each = param.extra_attrs
    name     = each.key
    value    = each.value
  }
}

assert {
  condition     = false
  error_message = "intentional failure"
}
`)
	target := "locals {\n  a = 1\n}\n"
	origCopy := append([]byte(nil), target...)
	res, diags := p.Apply([]byte(target), "locals.tf", hclpatch.WithParams(map[string]any{
		"extra_attrs": map[string]string{"b": "two", "c": "three"},
	}))
	if !diags.HasErrors() || res != nil {
		t.Fatalf("expected atomic failure with nil result, got res=%v diags=%v", res, diags)
	}
	if !bytes.Equal([]byte(target), origCopy) {
		t.Fatalf("input slice was mutated")
	}
}

func TestPatchSetAndConcurrency(t *testing.T) {
	p1 := mustParse(t, `
param "env" { type = string }
select "resource" "aws_s3_bucket" "*" {
  patch_object "tags" {
    create_if_missing = true
    set "Env" { value = param.env }
  }
}
`)
	p2 := mustParse(t, `
param "protect" { type = bool }
select "resource" "aws_s3_bucket" "*" {
  ensure_block "lifecycle" {
    set "prevent_destroy" { value = param.protect }
  }
}
`)
	ps := hclpatch.NewPatchSet(p1, p2)

	target := []byte("resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"x\"\n}\n")

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			env := fmt.Sprintf("env-%d", id)
			protect := id%2 == 0
			res, diags := ps.Apply(target, "main.tf", hclpatch.WithCtyParams(map[string]cty.Value{
				"env":     cty.StringVal(env),
				"protect": cty.BoolVal(protect),
			}))
			if diags.HasErrors() {
				errs <- fmt.Errorf("goroutine %d: %s", id, diags.Error())
				return
			}
			out := string(res.Bytes)
			if !strings.Contains(out, fmt.Sprintf(`Env = %q`, env)) {
				errs <- fmt.Errorf("goroutine %d missing env %q:\n%s", id, env, out)
			}
			if !strings.Contains(out, fmt.Sprintf(`prevent_destroy = %v`, protect)) {
				errs <- fmt.Errorf("goroutine %d missing protect %v:\n%s", id, protect, out)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
