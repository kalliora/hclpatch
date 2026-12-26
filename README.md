# hclpatch

`hclpatch` is a Go library and CLI for patching Terraform and other HCL2 files using an HCL-based patch language.

It accepts dynamic input parameters and target HCL bytes, applies structural edits while keeping untouched lines and comments intact, and returns patched HCL bytes.

## Install

Library:

```sh
go get github.com/kalliora/hclpatch
```

CLI:

```sh
go install github.com/kalliora/hclpatch/cmd/hclpatch@latest
```

## Quick Example

Patch file (`harden-s3.hcl`):

```hcl
param "env" {
  type = string
  validation {
    condition     = contains(["dev", "staging", "prod"], param.env)
    error_message = "env must be dev, staging, or prod"
  }
}

select "resource" "aws_s3_bucket" "*" {
  expect { min = 1 }

  patch_object "tags" {
    create_if_missing = true
    set "Environment" { value = param.env }
    set "ManagedBy"   { value = "ops" }
  }

  ensure_block "lifecycle" {
    set "prevent_destroy" {
      value = param.env == "prod"
    }
  }
}
```

Go usage:

```go
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/kalliora/hclpatch"
)

func main() {
	patch, diags := hclpatch.ParseFile("harden-s3.hcl")
	if diags.HasErrors() {
		log.Fatal(diags.Error())
	}

	target, err := os.ReadFile("main.tf")
	if err != nil {
		log.Fatal(err)
	}

	res, diags := patch.Apply(target, "main.tf", hclpatch.WithParams(map[string]any{
		"env": "prod",
	}))
	if diags.HasErrors() {
		log.Fatal(diags.Error())
	}

	if res.Changed {
		fmt.Print(res.Diff(target, "main.tf"))
	}
}
```

## Go API

### Parsing

- `Parse(src []byte, filename string) (*Patch, hcl.Diagnostics)` — compiles a patch from bytes.
- `ParseFile(path string) (*Patch, hcl.Diagnostics)` — reads and compiles a patch file.
- `*Patch` is immutable and safe to call `Apply` on concurrently.
- `p.Meta()` returns the `patch { ... }` metadata (`Name`, `Description`, `Version`).
- `p.Params()` returns declared parameter specs (`Name`, `Description`, `Type`, `Required`).

### Applying

- `p.Apply(target []byte, filename string, opts ...ApplyOption) (*Result, hcl.Diagnostics)`
- `NewPatchSet(patches ...*Patch).Apply(target []byte, filename string, opts ...ApplyOption) (*Result, hcl.Diagnostics)` — runs patches sequentially; fails atomically if any patch returns an error.

Options:

- `WithParams(map[string]any)` — passes Go values (`string`, `bool`, numeric types, slices, `map[string]...`, or `cty.Value`).
- `WithCtyParams(map[string]cty.Value)` — passes `cty.Value` inputs directly.
- `WithParentEvalContext(*hcl.EvalContext)` — exposes variables and functions from an outer HCL context.
- `WithStrictFormatting(bool)` — runs full `hclwrite.Format` on output (default: `false`, minimal diff).
- `WithValidateOutput(bool)` — re-parses output with `hclsyntax.ParseConfig` before returning (default: `true`).

`Result` fields and methods:

- `Bytes []byte` — patched HCL content.
- `Changed bool` — `true` if `Bytes` differs from input.
- `Changes []Change` — ordered log of applied edits (`Op`, `Path`, `Action`, `Location`).
- `Diff(original []byte, filename string) string` — unified diff (empty if unchanged).

## Embedding in Higher-Level HCL

`hclpatch` can be embedded inside another HCL configuration parsed with `hashicorp/hcl/v2`.

Pass the outer file's raw `[]byte` as `src` so `expr = ...` and `body { ... }` can slice verbatim HCL syntax.

### 1. Dedicated Nested Block

```hcl
pipeline "deploy" {
  target_file = "main.tf"

  patch "add-tags" {
    select "resource" "aws_s3_bucket" "*" {
      patch_object "tags" {
        create_if_missing = true
        set "Owner" { value = "sre" }
      }
    }
  }
}
```

```go
pipeSchema := &hcl.BodySchema{
	Attributes: []hcl.AttributeSchema{{Name: "target_file", Required: true}},
	Blocks:     []hcl.BlockHeaderSchema{hclpatch.BlockHeaderSchema("patch", "name")},
}
content, diags := pipeBlock.Body.Content(pipeSchema)
patch, diags := hclpatch.ParseBody(content.Blocks[0].Body, outerSrc, "pipeline.hcl")
```

### 2. Inline with `gohcl` (`hcl:",remain"`)

```go
type Step struct {
	Name   string   `hcl:"name,label"`
	Target string   `hcl:"target"`
	Patch  hcl.Body `hcl:",remain"`
}

var step Step
diags := gohcl.DecodeBody(block.Body, nil, &step)
patch, diags := hclpatch.ParseBody(step.Patch, outerSrc, "config.hcl")
```

### 3. Partial Extraction (`ParsePartialBody`)

If host blocks and attributes still need to be decoded after extracting patch statements:

```go
patch, remain, diags := hclpatch.ParsePartialBody(file.Body, outerSrc, "mixed.hcl")
hostContent, diags := remain.Content(hostSchema)
```

### 4. Sharing Host Variables and Functions

Pass the host `*hcl.EvalContext` to `Apply`:

```go
res, diags := patch.Apply(target, "main.tf",
	hclpatch.WithParentEvalContext(hostCtx),
	hclpatch.WithParams(params),
)
```

## CLI

```sh
hclpatch -patch <file> [-target <file>] [flags]
```

Flags:

- `-patch <path>` — path to patch file (required).
- `-target <path>` — target HCL file (reads stdin if omitted).
- `-out <path>` — write output to file (defaults to stdout).
- `-in-place` — overwrite `-target` in place when changed.
- `-diff` — print unified diff instead of full output.
- `-check` — dry run; exits `2` if changes would be made, `0` if unchanged.
- `-format` — run full `hclwrite.Format` on output.
- `-param key=value` — repeatable parameter (parsed as HCL literal if valid, else string).
- `-params-json <json|@file>` — JSON object of parameters, or `@path/to/file.json`.

Exit codes: `0` success/unchanged, `1` error, `2` changes needed (with `-check`).

## Patch Language Reference

See [docs/dsl.md](docs/dsl.md).

## License

Apache-2.0. See [LICENSE](LICENSE).
