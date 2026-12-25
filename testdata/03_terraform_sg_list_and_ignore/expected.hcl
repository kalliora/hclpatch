resource "aws_security_group" "app" {
  name = "app-sg"

  ingress {
    from_port = 443
    to_port   = 443
    protocol  = "tcp"
    cidr_blocks = [
      "10.0.0.0/8",
      "203.0.113.0/24",
    ]
  }

  lifecycle {
    ignore_changes = [description, tags["LastUpdated"]]
  }
}
