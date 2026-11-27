terraform {
  required_version = ">= 1.5"

  required_providers {
    aws = {
      source = "hashicorp/aws"
      # Same floor as ../aws: the version `terraform validate` was run with. Nothing here was planned
      # or applied against AWS.
      version = ">= 6.74"
    }
  }
}

# This module configures no provider. The caller configures the AWS provider (region, credentials),
# so no account id or region is hard-coded here.
data "aws_caller_identity" "current" {}

data "aws_partition" "current" {}

data "aws_region" "current" {}

data "aws_availability_zones" "available" {
  state = "available"
}
