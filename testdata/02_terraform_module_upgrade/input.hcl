terraform {
  required_version = ">= 1.6.0"
}

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.1.0"
  name    = "main"
}

module "eks" {
  source  = "terraform-aws-modules/eks/aws"
  version = "20.0.0"
}
