param "source_prefix" { type = string }
param "new_version"   { type = string }
param "state_bucket"  { type = string }
param "region"        { type = string }

select "module" "*" {
  where = startswith(coalesce(attr_value("source"), ""), param.source_prefix)
  expect { min = 1 }

  set "version" {
    value = param.new_version
  }
}

ensure_block "terraform" {
  ensure_block "backend" "s3" {
    set "bucket"  { value = param.state_bucket }
    set "region"  { value = param.region }
    set "encrypt" { value = true }
  }
}
