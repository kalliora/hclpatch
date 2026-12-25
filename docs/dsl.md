# Patch Language Reference

Patch files are valid HCL2 documents. Operations execute in top-to-bottom order.

## Top-Level Blocks

### `patch` (optional, at most one)

Metadata and default formatting option.

```hcl
patch {
  name        = "harden-s3"
  description = "Add required tags and lifecycle protection"
  version     = "1.0"
  format      = false # optional; run full hclwrite.Format on output (default: false)
}
```

### `param "<name>"`

Declares an input parameter. Undeclared parameters passed by the caller cause an error.

```hcl
param "env" {
  type        = string # any HCL type constraint (string, number, bool, list(...), map(...), object(...), any)
  description = "Target environment"
  default     = "dev"  # omit to make the parameter required

  validation {
    condition     = contains(["dev", "staging", "prod"], param.env)
    error_message = "env must be dev, staging, or prod"
  }
}
```

Parameters are accessed via `param.<name>`.

### `locals`

Computed values available via `local.<name>`. Locals may reference `param.*` and other `local.*` values in any order (cycles are rejected).

```hcl
locals {
  prefix = "acme-${param.env}"
}
```

## `value` vs `expr` (Quasiquoting)

Attributes and list/object entries take either `value` or `expr` (mutually exclusive):

- **`value = <hcl-expr>`** evaluates at patch time against `param.*`, `local.*`, `each.*`, stdlib functions, and target inspection functions, then writes the resulting `cty.Value` as an HCL literal. `value = null` writes literal `null` (it does not delete the attribute).
- **`expr = <hcl-expr>`** writes target HCL verbatim (so `var.foo`, `local.tags`, `aws_s3_bucket.this.id`, and `"${var.name}-bucket"` are not evaluated at patch time and need no escaping).

Inside `expr = ...` and `body { ... }`, three splice functions inject patch-time values:

| Function | Alias | Behavior |
| :--- | :--- | :--- |
| `eval(<expr>)` | `hclpatch_eval(<expr>)` | Evaluates `<expr>` at patch time and splices the result as an HCL literal. Inside a quoted string interpolation (`"${eval(param.env)}-${var.name}"`), primitive values splice directly (`"prod-${var.name}"`). |
| `raw(<string-expr>)` | `hclpatch_raw(<string-expr>)` | Evaluates `<string-expr>` to a string, validates it as an HCL expression, and splices the raw expression tokens (e.g. `raw("aws_s3_bucket.${label(1)}.id")`). |
| `current()` | `hclpatch_current()` | Available inside `set` and `patch_object.set` when the target already exists; splices the existing expression verbatim. |

## Common Operation Attributes

Every operation supports:

- `when = <bool>` — skips the operation if `false`.
- `for_each = <map|object|set|list>` — runs the operation once per element with `each.key` and `each.value` in scope. Maps/objects iterate in sorted key order.

## Selectors

### `select`

Matches child blocks of the current body and runs nested operations against each match. Operations valid at the root body are also valid inside `select`, `add_block`, and `ensure_block`.

Static header forms:

```hcl
select "terraform" { ... }
select "module" "*" { ... }
select "resource" "aws_s3_bucket" "app_*" { ... }
select "resource" "/^aws_(s3|ec2)_/" "*" { ... }
```

Dynamic forms (when type or labels come from `param.*` or `local.*`):

```hcl
select "resource" {
  labels = ["aws_s3_bucket", param.resource_name]
  ...
}

select {
  type   = param.block_type
  labels = param.block_labels
  ...
}
```

Pattern syntax for type and labels:

- `/pattern/` — Go regular expression (counts as wildcard).
- `*` / `?` — glob (`*` matches any sequence of characters, `?` matches one character; counts as wildcard).
- Any other string — exact match (non-wildcard).

Optional attributes and blocks inside `select`:

- `where = <bool>` — evaluated per candidate block with inspection functions bound to that block.
- `expect { min = N, max = N }` or `expect { exact = N }` — asserts match count.

**Default match count rule** (applies to `select`, `remove_block`, and `rename_block`):

- Non-wildcard selector without `expect`: requires at least 1 match (`min = 1`). Add `expect { min = 0 }` to allow 0 matches.
- Wildcard selector without `expect`: allows 0 matches (`min = 0`). Add `expect { min = 1 }` to require matches.

## Operations

### `set ["<attr>"]`

Creates or updates an attribute. Omit the label and set `name = <expr>` for dynamic attribute names.

```hcl
set "instance_type" {
  value   = param.instance_type  # or expr = ...
  mode    = "upsert"             # "upsert" (default), "create_only", or "update_only"
  comment = "Set by ops"         # optional; added when creating the attribute
}
```

Updating an existing attribute preserves its position, leading comments, and trailing inline comments. If the new expression is token-identical to the existing expression, no edit is made.

### `remove ["<attr>"]`

Deletes an attribute. Supports dynamic `name`.

```hcl
remove "deprecated_flag" {
  required = false # default false; set true to fail if missing
}
```

### `rename ["<attr>"]`

Renames an attribute while preserving its expression, position, and comments. Supports dynamic `name`. Fails if `to` already exists.

```hcl
rename "acl" {
  to       = "deprecated_acl"
  required = false
}
```

### `patch_object ["<attr>"]`

Edits keys inside an HCL object literal (`{ ... }`), preserving formatting, sibling keys, and inline comments. Supports dynamic `name`.

```hcl
patch_object "tags" {
  create_if_missing = true # default false; creates `{}` if attribute is absent

  set "Environment" {
    value = param.env      # or expr = ... (supports current())
    mode  = "upsert"       # "upsert", "create_only", "update_only"
  }

  set {
    key   = param.custom_key
    value = "yes"
  }

  remove "LegacyTag" {}

  rename "Env" {
    to = "Environment"
  }

  merge {
    value = param.extra_tags # map/object; keys inserted in sorted order
    mode  = "upsert"
  }
}
```

### `patch_list ["<attr>"]`

Edits elements inside an HCL list/tuple literal (`[ ... ]`), preserving formatting and inline comments. Supports dynamic `name`.

```hcl
patch_list "cidr_blocks" {
  create_if_missing = true # default false; creates `[]` if attribute is absent

  append {
    value  = param.office_cidr # or expr = ...
    unique = true              # default false; skip if already present
  }

  prepend {
    expr   = var.primary_cidr
    unique = true
  }

  remove {
    value = "0.0.0.0/0" # or expr = ...
  }

  replace {
    match_value = "10.0.0.0/8"  # or match_expr = ...
    value       = "10.1.0.0/16" # or expr = ...
  }
}
```

### `add_block ["<type>" "<label>"...]`

Appends or prepends a new block. Supports dynamic `type`/`labels`, `position = "end" | "start"`, `comment`, a verbatim `body { ... }` template (with `eval()`/`raw()` splices), and/or nested operations.

```hcl
add_block "resource" "aws_s3_bucket_public_access_block" {
  position = "end"
  comment  = "Block public access"
  body {
    bucket                  = raw("aws_s3_bucket.${param.name}.id")
    block_public_acls       = true
    block_public_policy     = true
    ignore_public_acls      = true
    restrict_public_buckets = true
  }
}
```

### `ensure_block ["<type>" "<label>"...]`

Idempotent block upsert. If matching block(s) exist (respecting optional `where`), runs nested operations against them. Otherwise creates the block (applying `body` if given, then nested operations). Creating a block requires a non-wildcard selector.

```hcl
ensure_block "lifecycle" {
  set "prevent_destroy" {
    value = true
  }
}
```

### `remove_block ["<type>" "<label>"...]`

Removes matching child blocks. Supports dynamic `type`/`labels`, `where`, and `expect`.

```hcl
remove_block "resource" "aws_instance" "legacy_*" {
  expect { min = 0 }
}
```

### `rename_block ["<type>" "<label>"...]`

Renames matching block types and/or labels. Supports `to_type`, `to_labels`, `where`, `expect`, and `update_refs = true`.

When `update_refs = true`, matching references across the file are rewritten for standard Terraform block types (`resource`, `data`, `variable`, `module`) and generic `<type>.<label...>` blocks.

```hcl
rename_block "resource" "aws_instance" "old_web" {
  to_labels   = ["aws_instance", "web"]
  update_refs = true
}
```

### `replace_ref`

Rewrites variable/traversal prefixes across all expressions in the current body (and its nested blocks).

```hcl
replace_ref {
  from = ["var", "old_vpc_id"]
  to   = ["var", "vpc_id"]
}
```

### `assert`

Fails the patch atomically if `condition` evaluates to `false`.

```hcl
assert {
  condition     = count_blocks("resource", "aws_s3_bucket", "*") > 0
  error_message = "Expected at least one aws_s3_bucket resource"
}
```

## Target Inspection Functions

Available in `where`, `when`, `assert`, `value`, and `eval(...)` (bound to the currently selected body):

| Function | Return Type | Description |
| :--- | :--- | :--- |
| `block_type()` | `string` | Current block type (`""` at root). |
| `labels()` | `list(string)` | Current block labels. |
| `label(i)` | `string` | Label at 0-based index `i`. |
| `has_attr(name)` | `bool` | Whether the current body defines attribute `name`. |
| `attr_raw(name)` | `string` | Trimmed raw HCL expression source of `name`, or `""` if missing. |
| `attr_value(name)` | `dynamic` | Constant `cty.Value` of `name` if statically evaluable, otherwise `null`. |
| `attr_kind(name)` | `string` | One of `"missing"`, `"literal"`, `"object"`, `"tuple"`, `"template"`, `"traversal"`, `"function"`, `"conditional"`, `"for"`, `"other"`. |
| `has_block(type, labels...)` | `bool` | Whether a matching child block exists (supports wildcards/regex). |
| `count_blocks(type, labels...)` | `number` | Number of matching child blocks (supports wildcards/regex). |
| `object_has_key(attr, key)` | `bool` | Whether object-literal attribute `attr` contains `key`. |
| `list_contains(attr, val)` | `bool` | Whether list-literal attribute `attr` contains `val` (value or raw expr string). |

Standard HCL/cty functions are also available: `abs`, `can`, `ceil`, `chomp`, `chunklist`, `coalesce`, `coalescelist`, `compact`, `concat`, `contains`, `distinct`, `element`, `endswith`, `flatten`, `floor`, `format`, `formatdate`, `formatlist`, `indent`, `index`, `int`, `join`, `jsondecode`, `jsonencode`, `keys`, `length`, `lookup`, `lower`, `max`, `merge`, `min`, `parseint`, `pow`, `range`, `regex`, `regexall`, `regexreplace`, `replace`, `reverse`, `setintersection`, `setproduct`, `setsubtract`, `setunion`, `slice`, `sort`, `split`, `startswith`, `strcontains`, `strlen`, `substr`, `title`, `tobool`, `tolist`, `tomap`, `tonumber`, `toset`, `tostring`, `trim`, `trimprefix`, `trimspace`, `trimsuffix`, `try`, `upper`, `values`, `zipmap`.
