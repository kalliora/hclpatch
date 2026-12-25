param "task_name" { type = string }
param "memory_mb" { type = number }
param "image_tag" { type = string }

select "job" "*" {
  expect { min = 1 }

  select "group" "*" {
    select "task" {
      labels = [param.task_name]

      select "config" {
        set "image" {
          value = "ghcr.io/acme/api:${param.image_tag}"
        }
      }

      ensure_block "resources" {
        set "memory" { value = param.memory_mb }
      }

      ensure_block "logs" {
        body {
          max_files     = 5
          max_file_size = eval(param.memory_mb / 16)
        }
      }
    }
  }
}
