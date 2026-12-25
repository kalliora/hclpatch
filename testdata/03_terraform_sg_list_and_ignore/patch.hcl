param "office_cidr" { type = string }

select "resource" "aws_security_group" "app" {
  select "ingress" {
    where = attr_value("from_port") == 443

    patch_list "cidr_blocks" {
      remove { value = "0.0.0.0/0" }
      append {
        value  = param.office_cidr
        unique = true
      }
    }
  }

  ensure_block "lifecycle" {
    patch_list "ignore_changes" {
      create_if_missing = true
      append {
        expr   = tags["LastUpdated"]
        unique = true
      }
    }
  }
}
