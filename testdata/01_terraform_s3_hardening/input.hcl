# Primary application bucket
resource "aws_s3_bucket" "app" {
  bucket = "acme-app-data"

  tags = {
    Name = "app-data" # preserve this comment
  }
}

resource "aws_s3_bucket" "audit" {
  bucket = "acme-audit-logs"
  tags   = var.shared_tags

  lifecycle {
    prevent_destroy = false
  }
}
