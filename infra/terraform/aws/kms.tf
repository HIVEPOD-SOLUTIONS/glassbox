locals {
  account_id = data.aws_caller_identity.current.account_id
  partition  = data.aws_partition.current.partition

  tags = merge(var.tags, {
    app         = "glassbox"
    environment = var.environment
    managed-by  = "terraform"
  })

  # AWS allows 7 to 30 days between ScheduleKeyDeletion and the key being gone. Use the longest, so a
  # mistaken or malicious deletion can be cancelled for as long as possible: deleting a signing key
  # halts a service, and deleting a wrap key makes the vault (recipient data) or the charity root
  # unrecoverable. (prevent_destroy below stops Terraform from scheduling deletion at all.)
  deletion_window_in_days = 30

  # Ed25519 record-signing keys. The service that signs with each is in key_signers.
  ed25519_keys = {
    log       = "transparency log checkpoints"
    api       = "records the API signs (donations, appeals)"
    rules     = "case decisions and payout approvals"
    gateway   = "agent.action and gateway.block records"
    payout    = "payout.sent records"
    anchor    = "checkpoint.anchor records"
    inference = "inference receipts"
    publisher = "model manifests"
    chainsync = "records the chainsync service signs (delegation sync and funding records)"
    charity   = "charity identity as a plain KMS Ed25519 key. NOT used by any service today: the Biscuit root cannot sign through KMS, so the charity root is the envelope-encrypted seed under the charity-wrap key. Provisioned for the day biscuit-go gains a signer interface."
  }

  # secp256k1 chain-account keys.
  secp256k1_keys = {
    me-operator       = "anchor operator account on the ME chain"
    me-agent          = "gateway payout agent account on the ME chain"
    me-admin          = "delegations contract admin account (chainsync signs delegation sync with it; chainctl uses it from an administrator's machine)"
    me-funder         = "chainsync funding account: tops up the gas balance of the addresses in FUND_ADDRESSES, within a daily budget"
    me-deployer       = "contract deployer account (used from an administrator's machine, never deployed)"
    me-treasury-admin = "treasury contract admin account: the API signs the treasury controls with it (docs/treasury-controls.md), after a second administrator approves"
  }

  # Symmetric wrapping keys: the vault data key and the charity root seed are stored only as
  # ciphertext under these, unwrapped once at start (kms:Decrypt with an encryption context).
  wrap_keys = {
    vault        = { purpose = "vault", description = "wraps the AES-256 vault data key (recipient phone, name, salt)" }
    charity-wrap = { purpose = "charity-root-seed", description = "wraps the charity root seed (the Biscuit root key and delegation signer)" }
  }

  # Which service role may call kms:Sign on each asymmetric key (see docs/kms.md, Key inventory).
  # A key mapped to [] is usable by nobody until extra_signer_arns names someone.
  key_signers = {
    log               = ["log"]
    api               = ["api"]
    rules             = ["api"]
    gateway           = ["gateway"]
    payout            = ["gateway"]
    anchor            = ["anchor"]
    inference         = ["inference"]
    publisher         = ["publisher"]
    chainsync         = ["chainsync"]
    charity           = []
    me-operator       = ["anchor"]
    me-treasury-admin = var.dashboard_treasury_controls ? ["api"] : []
    me-agent          = ["gateway"]
    me-admin          = ["chainsync"]
    me-funder         = ["chainsync"]
    me-deployer       = []
  }

  # The role a service runs as, by name. Built from names, not from the role resources, so the key
  # policies and the roles do not depend on each other.
  role_arn = {
    for svc in keys(local.services) : svc => "arn:${local.partition}:iam::${local.account_id}:role/${var.name_prefix}-${svc}"
  }

  sign_allowed = {
    for k, svcs in local.key_signers : k => concat(
      [for s in svcs : local.role_arn[s]],
      lookup(var.extra_signer_arns, k, [])
    )
  }

  key_arns = merge(
    { for k, v in aws_kms_key.signing : k => v.arn },
    { for k, v in aws_kms_key.wrap : k => v.arn },
  )
}

# ---- key policies -------------------------------------------------------------------------------
#
# Three layers, from docs/kms.md ("Key policy"):
#   1. The account root is allowed kms:*, which is what lets IAM policies (one per service, iam.tf)
#      grant use of the key. Nothing else is granted to services here.
#   2. Key administrators may manage keys but are given no kms:Sign / kms:Decrypt.
#   3. Explicit denies: only administrators may schedule deletion, disable or re-policy a key, and
#      only the owning service roles may sign (or, for the wrap keys, only the API role may decrypt, and
#      decrypt or generate data keys only with the right encryption context; Encrypt and ReEncrypt are denied to everyone).
# Deny statements are written with aws:PrincipalArn conditions; the exact behaviour of these policies
# was not tested against AWS (see README).

data "aws_iam_policy_document" "signing_key" {
  for_each = merge(local.ed25519_keys, local.secp256k1_keys)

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
    sid    = "KeyAdministrators"
    effect = "Allow"
    actions = [
      "kms:Create*", "kms:Describe*", "kms:Enable*", "kms:List*", "kms:Put*", "kms:Update*",
      "kms:Revoke*", "kms:Disable*", "kms:Get*", "kms:Delete*", "kms:TagResource",
      "kms:UntagResource", "kms:ScheduleKeyDeletion", "kms:CancelKeyDeletion",
    ]
    resources = ["*"]
    principals {
      type        = "AWS"
      identifiers = var.key_administrator_arns
    }
  }

  statement {
    sid       = "OnlyAdministratorsChangeOrRemoveTheKey"
    effect    = "Deny"
    actions   = ["kms:ScheduleKeyDeletion", "kms:DisableKey", "kms:PutKeyPolicy"]
    resources = ["*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    condition {
      test     = "StringNotEquals"
      variable = "aws:PrincipalArn"
      values   = var.key_administrator_arns
    }
  }

  statement {
    sid       = "OnlyTheOwningRolesSign"
    effect    = "Deny"
    actions   = ["kms:Sign"]
    resources = ["*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    # With no allowed signer the list would be empty, which a condition cannot express, so a role
    # that does not exist stands in: the deny then applies to everyone.
    condition {
      test     = "StringNotEquals"
      variable = "aws:PrincipalArn"
      values = length(local.sign_allowed[each.key]) > 0 ? local.sign_allowed[each.key] : [
        "arn:${local.partition}:iam::${local.account_id}:role/${var.name_prefix}-no-signer-allowed"
      ]
    }
  }
}

data "aws_iam_policy_document" "wrap_key" {
  for_each = local.wrap_keys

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
    sid    = "KeyAdministrators"
    effect = "Allow"
    actions = [
      "kms:Create*", "kms:Describe*", "kms:Enable*", "kms:List*", "kms:Put*", "kms:Update*",
      "kms:Revoke*", "kms:Disable*", "kms:Get*", "kms:Delete*", "kms:TagResource",
      "kms:UntagResource", "kms:ScheduleKeyDeletion", "kms:CancelKeyDeletion",
    ]
    resources = ["*"]
    principals {
      type        = "AWS"
      identifiers = var.key_administrator_arns
    }
  }

  statement {
    sid       = "OnlyAdministratorsChangeOrRemoveTheKey"
    effect    = "Deny"
    actions   = ["kms:ScheduleKeyDeletion", "kms:DisableKey", "kms:PutKeyPolicy"]
    resources = ["*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    condition {
      test     = "StringNotEquals"
      variable = "aws:PrincipalArn"
      values   = var.key_administrator_arns
    }
  }

  statement {
    sid       = "NoPlainEncrypt"
    effect    = "Deny"
    actions   = ["kms:Encrypt", "kms:ReEncrypt*"]
    resources = ["*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
  }

  # Only the API's role unwraps, so an IAM policy that allows kms:Decrypt (an account administrator's,
  # say) cannot unwrap the charity root seed or the vault key. Written like OnlyTheOwningRolesSign.
  statement {
    sid       = "OnlyTheApiRoleDecrypts"
    effect    = "Deny"
    actions   = ["kms:Decrypt"]
    resources = ["*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    condition {
      test     = "StringNotEquals"
      variable = "aws:PrincipalArn"
      values   = [local.role_arn["api"]]
    }
  }

  # A request without this encryption context (or with another purpose) is refused even if an IAM
  # policy would allow it, so a blob wrapped for one purpose cannot be unwrapped for another.
  statement {
    sid       = "OnlyThisPurposeUnwraps"
    effect    = "Deny"
    actions   = ["kms:Decrypt", "kms:GenerateDataKey*"]
    resources = ["*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    condition {
      test     = "StringNotEquals"
      variable = "kms:EncryptionContext:purpose"
      values   = [each.value.purpose]
    }
  }
}

# ---- keys ---------------------------------------------------------------------------------------
#
# Asymmetric keys: customer_master_key_spec and key_usage are set; enable_key_rotation is NOT set,
# because AWS does not rotate asymmetric keys (rotation means a new key, a new DID or address, see
# docs/kms.md "Rotation and its limits").

resource "aws_kms_key" "signing" {
  for_each = merge(local.ed25519_keys, local.secp256k1_keys)

  description              = "glassbox ${var.environment} ${each.key}: ${each.value}"
  key_usage                = "SIGN_VERIFY"
  customer_master_key_spec = contains(keys(local.ed25519_keys), each.key) ? "ECC_NIST_EDWARDS25519" : "ECC_SECG_P256K1"
  deletion_window_in_days  = local.deletion_window_in_days
  policy                   = data.aws_iam_policy_document.signing_key[each.key].json
  tags                     = merge(local.tags, { role = each.key })

  lifecycle {
    # Destroying a signing key halts a service and orphans its identity (every old record names
    # this key's DID). Remove this only on purpose.
    prevent_destroy = true
  }
}

resource "aws_kms_key" "wrap" {
  for_each = local.wrap_keys

  description              = "glassbox ${var.environment} ${each.key}: ${each.value.description}"
  key_usage                = "ENCRYPT_DECRYPT"
  customer_master_key_spec = "SYMMETRIC_DEFAULT"
  enable_key_rotation      = true # symmetric keys only: KMS keeps old key material, so old ciphertexts still open
  deletion_window_in_days  = local.deletion_window_in_days
  policy                   = data.aws_iam_policy_document.wrap_key[each.key].json
  tags                     = merge(local.tags, { role = each.key })

  lifecycle {
    # Destroying a wrap key makes the vault, or the charity root, unrecoverable.
    prevent_destroy = true
  }
}

resource "aws_kms_alias" "signing" {
  for_each = aws_kms_key.signing

  name          = "alias/${var.name_prefix}-${each.key}"
  target_key_id = each.value.key_id
}

resource "aws_kms_alias" "wrap" {
  for_each = aws_kms_key.wrap

  name          = "alias/${var.name_prefix}-${each.key}"
  target_key_id = each.value.key_id
}
