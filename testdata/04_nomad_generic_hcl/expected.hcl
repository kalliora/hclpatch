job "api-service" {
  datacenters = ["dc1"]

  group "app" {
    task "api" {
      driver = "docker"

      config {
        image = "ghcr.io/acme/api:v2.4.1"
      }

      resources {
        cpu    = 500
        memory = 1024
      }

      logs {
        max_files     = 5
        max_file_size = 64
      }
    }
  }
}
