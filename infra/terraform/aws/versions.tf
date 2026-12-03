terraform {
  # 1.11 for write-only arguments and ephemeral resources, which keep the Valkey auth token out of the
  # state (valkey.tf). Nothing else in the module needs more than 1.5.
  required_version = ">= 1.11"

  required_providers {
    aws = {
      source = "hashicorp/aws"
      # Validated with hashicorp/aws 6.74.0 (`terraform init -backend=false && terraform validate`,
      # 2026-11-27), which accepts customer_master_key_spec = "ECC_NIST_EDWARDS25519". Earlier 6.x
      # releases were not tried, so the floor is the version that was actually checked. Validate only
      # reads the provider schema: nothing here has been planned or applied against AWS.
      version = ">= 6.74"
    }
  }
}

# This module configures no provider. The caller configures the AWS provider (region, credentials)
# so nothing here hard-codes an account or a region.
data "aws_caller_identity" "current" {}

data "aws_partition" "current" {}
