job "api-service" {
  datacenters = ["dc1"]

  group "app" {
    task "api" {
      driver = "docker"

      config {
        image = "ghcr.io/acme/api:v2.3.0"
      }

      resources {
        cpu    = 500
        memory = 512
      }
    }
  }
}
