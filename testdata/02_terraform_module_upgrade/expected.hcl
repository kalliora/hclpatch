terraform {
  required_version = ">= 1.6.0"

  backend "s3" {
    bucket  = "acme-tf-state"
    region  = "us-east-1"
    encrypt = true
  }
}

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.8.0"
  name    = "main"
}

module "eks" {
  source  = "terraform-aws-modules/eks/aws"
  version = "20.0.0"
}
