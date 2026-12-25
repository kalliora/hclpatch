# Primary application bucket
resource "aws_s3_bucket" "app" {
  bucket = "acme-app-data"

  tags = {
    Name        = "app-data" # preserve this comment
    Environment = "prod"
    ManagedBy   = "ops"
    CostCenter  = "platform"
  }

  lifecycle {
    prevent_destroy = true
  }
}

resource "aws_s3_bucket" "audit" {
  bucket = "acme-audit-logs"
  tags = merge(var.shared_tags, {
    Environment = "prod"
    ManagedBy   = "ops"
  })

  lifecycle {
    prevent_destroy = true
  }
}
