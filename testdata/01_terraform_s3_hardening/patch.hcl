patch {
  name = "harden-s3"
}

param "env" {
  type = string
}

param "extra_tags" {
  type    = map(string)
  default = {}
}

select "resource" "aws_s3_bucket" "*" {
  expect { min = 1 }

  patch_object "tags" {
    when              = !has_attr("tags") || attr_kind("tags") == "object"
    create_if_missing = true

    set "Environment" { value = param.env }
    set "ManagedBy"   { value = "ops" }
    merge             { value = param.extra_tags }
  }

  set "tags" {
    when = has_attr("tags") && attr_kind("tags") != "object" && !strcontains(attr_raw("tags"), "ManagedBy")
    expr = merge(current(), {
      Environment = eval(param.env)
      ManagedBy   = "ops"
    })
  }

  ensure_block "lifecycle" {
    set "prevent_destroy" {
      value = param.env == "prod"
    }
  }
}
