package hclpatch_test

import (
	"strings"
	"testing"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/kalliora/hclpatch"
	"github.com/zclconf/go-cty/cty"
)

func TestEmbedDedicatedBlockSchema(t *testing.T) {
	outerSrc := []byte(`
pipeline "deploy" {
  target_file = "main.tf"

  patch "add-tag" {
    param "owner" {
      type = string
    }
    select "resource" "aws_s3_bucket" "*" {
      patch_object "tags" {
        create_if_missing = true
        set "Owner" { value = param.owner }
        set "Ref"   { expr  = var.team_ref }
      }
    }
  }
}
`)
	file, diags := hclsyntax.ParseConfig(outerSrc, "pipeline.hcl", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("parse outer: %s", diags.Error())
	}

	rootSchema := &hcl.BodySchema{
		Blocks: []hcl.BlockHeaderSchema{
			{Type: "pipeline", LabelNames: []string{"name"}},
		},
	}
	rootContent, diags := file.Body.Content(rootSchema)
	if diags.HasErrors() {
		t.Fatalf("root content: %s", diags.Error())
	}

	pipeSchema := &hcl.BodySchema{
		Attributes: []hcl.AttributeSchema{
			{Name: "target_file", Required: true},
		},
		Blocks: []hcl.BlockHeaderSchema{
			hclpatch.BlockHeaderSchema("patch", "name"),
		},
	}
	pipeContent, diags := rootContent.Blocks[0].Body.Content(pipeSchema)
	if diags.HasErrors() {
		t.Fatalf("pipeline content: %s", diags.Error())
	}

	patchBlk := pipeContent.Blocks[0]
	patch, diags := hclpatch.ParseBody(patchBlk.Body, outerSrc, "pipeline.hcl")
	if diags.HasErrors() {
		t.Fatalf("ParseBody: %s", diags.Error())
	}

	target := []byte(`resource "aws_s3_bucket" "data" {
  bucket = "my-bucket"
}
`)
	res, diags := patch.Apply(target, "main.tf", hclpatch.WithParams(map[string]any{
		"owner": "sre",
	}))
	if diags.HasErrors() {
		t.Fatalf("Apply: %s", diags.Error())
	}
	out := string(res.Bytes)
	if !strings.Contains(out, `Owner = "sre"`) || !strings.Contains(out, `var.team_ref`) {
		t.Fatalf("unexpected patched output:\n%s", out)
	}
}

func TestEmbedGoHCLRemainAndParentEvalContext(t *testing.T) {
	type Step struct {
		Name   string   `hcl:"name,label"`
		Target string   `hcl:"target"`
		Remain hcl.Body `hcl:",remain"`
	}
	type Config struct {
		Steps []Step `hcl:"step,block"`
	}

	outerSrc := []byte(`
step "bump" {
  target = "main.tf"

  select "module" "vpc" {
    set "version" {
      value = host_env.vpc_version
    }
  }
}
`)
	file, diags := hclsyntax.ParseConfig(outerSrc, "config.hcl", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("parse outer: %s", diags.Error())
	}

	var cfg Config
	diags = gohcl.DecodeBody(file.Body, nil, &cfg)
	if diags.HasErrors() {
		t.Fatalf("gohcl.DecodeBody: %s", diags.Error())
	}
	if len(cfg.Steps) != 1 || cfg.Steps[0].Target != "main.tf" {
		t.Fatalf("unexpected decoded step: %+v", cfg.Steps)
	}

	patch, diags := hclpatch.ParseBody(cfg.Steps[0].Remain, outerSrc, "config.hcl")
	if diags.HasErrors() {
		t.Fatalf("ParseBody(Remain): %s", diags.Error())
	}

	hostCtx := &hcl.EvalContext{
		Variables: map[string]cty.Value{
			"host_env": cty.ObjectVal(map[string]cty.Value{
				"vpc_version": cty.StringVal("5.8.1"),
			}),
		},
	}

	target := []byte(`module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.0.0"
}
`)
	res, diags := patch.Apply(target, "main.tf", hclpatch.WithParentEvalContext(hostCtx))
	if diags.HasErrors() {
		t.Fatalf("Apply: %s", diags.Error())
	}
	if !strings.Contains(string(res.Bytes), `version = "5.8.1"`) {
		t.Fatalf("expected updated version:\n%s", res.Bytes)
	}
}

func TestEmbedParsePartialBody(t *testing.T) {
	outerSrc := []byte(`
target_glob = "*.tf"

metadata {
  author = "ops"
}

select "terraform" {
  set "required_version" {
    value = ">= 1.9.0"
  }
}
`)
	file, diags := hclsyntax.ParseConfig(outerSrc, "mixed.hcl", hcl.InitialPos)
	if diags.HasErrors() {
		t.Fatalf("parse outer: %s", diags.Error())
	}

	patch, remain, diags := hclpatch.ParsePartialBody(file.Body, outerSrc, "mixed.hcl")
	if diags.HasErrors() {
		t.Fatalf("ParsePartialBody: %s", diags.Error())
	}

	// Host decodes its own remaining attributes and blocks strictly via Content().
	hostSchema := &hcl.BodySchema{
		Attributes: []hcl.AttributeSchema{{Name: "target_glob", Required: true}},
		Blocks:     []hcl.BlockHeaderSchema{{Type: "metadata"}},
	}
	hostContent, diags := remain.Content(hostSchema)
	if diags.HasErrors() {
		t.Fatalf("remain.Content: %s", diags.Error())
	}
	globVal, _ := hostContent.Attributes["target_glob"].Expr.Value(nil)
	if globVal.AsString() != "*.tf" || len(hostContent.Blocks) != 1 {
		t.Fatalf("unexpected remaining host content")
	}

	res, diags := patch.Apply([]byte("terraform {\n  required_version = \">= 1.5.0\"\n}\n"), "versions.tf")
	if diags.HasErrors() {
		t.Fatalf("Apply: %s", diags.Error())
	}
	if !strings.Contains(string(res.Bytes), `required_version = ">= 1.9.0"`) {
		t.Fatalf("unexpected output:\n%s", res.Bytes)
	}
}
