terraform {
  required_version = ">= 1.5"

  required_providers {
    aws = {
      source = "hashicorp/aws"
      # Validated (`terraform init -backend=false && terraform validate`) with the provider version the
      # sibling module infra/terraform/aws recorded, 6.74.0. Validate only reads the provider schema:
      # nothing here has been planned or applied against AWS.
      version = ">= 6.74"
    }
  }
}

# This module configures no provider: the caller sets region and credentials.
data "aws_partition" "current" {}

data "aws_caller_identity" "current" {}
