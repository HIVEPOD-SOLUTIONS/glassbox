# One symmetric key for data at rest in this module (RDS, EKS secrets, EBS, ECR, log groups), unless
# the caller supplies one. The signing and wrapping keys of the application are in ../aws.

locals {
  create_kms  = var.kms_key_arn == null
  kms_key_arn = local.create_kms ? aws_kms_key.data[0].arn : var.kms_key_arn
}

data "aws_iam_policy_document" "data_key" {
  count = local.create_kms ? 1 : 0

  statement {
    sid       = "EnableIamPolicies"
    effect    = "Allow"
    actions   = ["kms:*"]
    resources = ["*"]
    principals {
      type        = "AWS"
      identifiers = ["arn:${local.partition}:iam::${local.account_id}:root"]
    }
  }

  statement {
    sid       = "CloudWatchLogsEncrypt"
    effect    = "Allow"
    actions   = ["kms:Encrypt*", "kms:Decrypt*", "kms:ReEncrypt*", "kms:GenerateDataKey*", "kms:Describe*"]
    resources = ["*"]
    principals {
      type        = "Service"
      identifiers = ["logs.${local.region}.amazonaws.com"]
    }
    condition {
      test     = "ArnLike"
      variable = "kms:EncryptionContext:aws:logs:arn"
      values   = ["arn:${local.partition}:logs:${local.region}:${local.account_id}:log-group:*"]
    }
  }
}

resource "aws_kms_key" "data" {
  count = local.create_kms ? 1 : 0

  description             = "${local.name}: data at rest (RDS, EKS secrets, EBS, ECR, logs)"
  enable_key_rotation     = true
  deletion_window_in_days = 30
  policy                  = data.aws_iam_policy_document.data_key[0].json
  tags                    = local.tags

  lifecycle {
    # Destroying this key makes the database, its backups and the cluster's secrets unreadable.
    prevent_destroy = true
  }
}

resource "aws_kms_alias" "data" {
  count = local.create_kms ? 1 : 0

  name          = "alias/${local.name}-data"
  target_key_id = aws_kms_key.data[0].key_id
}
