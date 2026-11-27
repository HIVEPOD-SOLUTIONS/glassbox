# EXAMPLE key policy: release kms:Decrypt (and nothing else of use) only to an enclave whose attestation
# document carries the measurements you published, so model weights or a wrapped secret can be opened
# inside the measured image and nowhere else.
#
# Condition keys and operator are taken from AWS's documentation, which was read for this module:
#   https://docs.aws.amazon.com/enclaves/latest/user/kms.html  (example key policy, StringEqualsIgnoreCase)
#   kms:RecipientAttestation:ImageSha384 (the image measurement, = PCR0) and
#   kms:RecipientAttestation:PCR<n> for n in the document's PCRs (the example uses PCR0 to PCR4 and PCR8).
# AWS's example grants Decrypt, GenerateDataKey and GenerateRandom; this one grants Decrypt only.
#
# NOT confirmed (no AWS account was used): that the policy below is accepted by KMS as written, and that an
# enclave built from the image behind allowed_pcr0 can in fact decrypt. DeriveSharedSecret is not used
# because the page read did not state whether the attestation condition keys apply to it.
#
# Without the condition, kms:Decrypt for the parent role would let ANY process on the parent open the
# secret. With it, a request that carries no attestation document does not satisfy the condition and is
# refused, per AWS: "If the request doesn't include an attestation document, the role doesn't have
# permission to call the operation because this condition cannot be satisfied."

locals {
  attestation_conditions = merge(
    var.allowed_pcr0 == null ? {} : {
      "kms:RecipientAttestation:ImageSha384" = var.allowed_pcr0
      "kms:RecipientAttestation:PCR0"        = var.allowed_pcr0
    },
    var.allowed_pcr1 == null ? {} : { "kms:RecipientAttestation:PCR1" = var.allowed_pcr1 },
    var.allowed_pcr2 == null ? {} : { "kms:RecipientAttestation:PCR2" = var.allowed_pcr2 },
    var.allowed_pcr8 == null ? {} : { "kms:RecipientAttestation:PCR8" = var.allowed_pcr8 },
  )
}

data "aws_iam_policy_document" "enclave_key_policy" {
  count = var.allowed_pcr0 == null ? 0 : 1

  # The only statement that can decrypt. There is deliberately no "enable IAM policies" statement for
  # the account root: that would let any IAM policy grant an unconditioned Decrypt.
  statement {
    sid       = "DecryptOnlyInsideTheMeasuredEnclave"
    effect    = "Allow"
    actions   = ["kms:Decrypt"]
    resources = ["*"]

    principals {
      type        = "AWS"
      identifiers = [aws_iam_role.parent.arn]
    }

    # One condition per measurement; KMS requires all of them to match (AND).
    dynamic "condition" {
      for_each = local.attestation_conditions
      content {
        test     = "StringEqualsIgnoreCase"
        variable = condition.key
        values   = [condition.value]
      }
    }
  }

  # Key administration without any use of the key material. These principals can still rewrite this policy:
  # they are inside the trust boundary of "only the measured enclave" (see README).
  statement {
    sid    = "KeyAdministrationNoUse"
    effect = "Allow"
    actions = [
      "kms:Describe*",
      "kms:Get*",
      "kms:List*",
      "kms:PutKeyPolicy",
      "kms:ScheduleKeyDeletion",
      "kms:CancelKeyDeletion",
      "kms:TagResource",
      "kms:UntagResource",
      "kms:EnableKey",
      "kms:DisableKey",
    ]
    resources = ["*"]

    principals {
      type = "AWS"
      # With no key_admin_arns the account root administers (AWS requires some principal to be able to).
      identifiers = length(var.key_admin_arns) == 0 ? ["arn:${local.partition}:iam::${data.aws_caller_identity.current.account_id}:root"] : var.key_admin_arns
    }
  }
}

resource "aws_kms_key" "model" {
  count                    = var.create_kms_key ? 1 : 0
  description              = "${var.name_prefix}: opens only inside the measured enclave"
  key_usage                = "ENCRYPT_DECRYPT"
  customer_master_key_spec = "SYMMETRIC_DEFAULT"
  enable_key_rotation      = true
  deletion_window_in_days  = 30
  policy                   = data.aws_iam_policy_document.enclave_key_policy[0].json
  tags                     = var.tags

  lifecycle {
    precondition {
      condition     = var.allowed_pcr0 != null
      error_message = "create_kms_key needs allowed_pcr0."
    }
  }
}
