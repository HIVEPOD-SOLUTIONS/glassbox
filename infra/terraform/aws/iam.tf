# One least-privilege IAM policy per service, matching docs/kms.md ("Least-privilege IAM"):
#   - kms:Sign and kms:GetPublicKey on exactly that service's keys, nothing else on them;
#   - kms:Decrypt on the vault and charity wrap keys (API only) with the encryption-context
#     condition, never kms:GenerateDataKey (that is for the human who wraps once, see wrap_once);
#   - secretsmanager:GetSecretValue on exactly that service's secrets.
#   - kms:GetPublicKey alone (never Sign) on keys a service only needs to derive an address from (pubkey_keys).
# No kms:*, no Encrypt, no Create*, Schedule*, Disable*, PutKeyPolicy or Tag* for any service.

locals {
  # What each service may use. unwrap lists wrap keys; secrets lists keys of local.secret_arns.
  base_services = {
    log = {
      sign_keys   = ["log"]
      unwrap      = []
      pubkey_keys = []
      secrets     = concat(["internal-token"], var.nats_enabled ? ["nats-url"] : [])
    }
    api = {
      sign_keys   = concat(["api", "rules"], var.dashboard_treasury_controls ? ["me-treasury-admin"] : [])
      unwrap      = ["vault", "charity-wrap"]
      pubkey_keys = []
      secrets     = concat(["internal-token", "staff-token", "database-url", "payout-token", "donation-token"], var.valkey_enabled ? ["valkey-url"] : [], var.nats_enabled ? ["nats-url"] : [])
    }
    gateway = {
      sign_keys   = ["gateway", "payout", "me-agent"]
      unwrap      = []
      pubkey_keys = []
      secrets     = concat(["internal-token", "payout-token"], keys(local.provider_secrets), var.valkey_enabled ? ["valkey-url"] : [], var.nats_enabled ? ["nats-url"] : [])
    }
    anchor = {
      sign_keys   = ["anchor", "me-operator"]
      unwrap      = []
      pubkey_keys = []
      secrets     = ["internal-token"]
    }
    # Chain sync and funding. Signs with its own record key, the funder key and the delegations admin
    # key; it may read (never sign with) the gateway's me-agent public key to derive the agent's address.
    chainsync = {
      sign_keys   = ["chainsync", "me-funder", "me-admin"]
      pubkey_keys = ["me-agent"]
      unwrap      = []
      secrets     = ["internal-token"]
    }
    # Outside this repository (docs/kms.md, "Not covered"): same rule if they use these roles.
    inference = {
      sign_keys   = ["inference"]
      unwrap      = []
      pubkey_keys = []
      secrets     = ["internal-token"]
    }
    publisher = {
      sign_keys   = ["publisher"]
      unwrap      = []
      pubkey_keys = []
      secrets     = ["internal-token"]
    }
    # (the Python agents get one role EACH, see agent_services below)
  }

  # One role per agent role (docs/kms.md, "Python: provenance and agents"). Each reads ONLY its own
  # agent-<role>-token, so an agent that handles applicant text (intake) cannot read the payout agent's Biscuit
  # token. The shared internal-token goes only to roles in var.agent_internal_token_roles: of the four,
  # only the intake agent's receipt sink calls /internal/* with it (see the variable). No KMS access.
  # The key is agent-<role> with underscores turned into dashes (agent-payout-reader).
  agent_services = {
    for r in var.agent_token_roles : "agent-${replace(r, "_", "-")}" => {
      sign_keys   = []
      unwrap      = []
      pubkey_keys = []
      secrets     = concat(contains(var.agent_internal_token_roles, r) ? ["internal-token"] : [], ["agent-${r}-token"])
    }
  }

  services = merge(local.base_services, local.agent_services)

  unwrap_statement = {
    vault        = { sid = "VaultKeyUnwrap", purpose = "vault" }
    charity-wrap = { sid = "CharitySeedUnwrap", purpose = "charity-root-seed" }
  }

  oidc_url = var.oidc_provider_arn == null ? "" : replace(var.oidc_provider_arn, "/^arn:[^:]+:iam::[0-9]+:oidc-provider\\//", "")

  # Roles exist only for services that have a service account and only when an OIDC provider is given.
  irsa_services = {
    for svc, sa in var.service_accounts : svc => sa
    if var.oidc_provider_arn != null && contains(keys(local.services), svc)
  }
}

data "aws_iam_policy_document" "service" {
  for_each = local.services

  dynamic "statement" {
    for_each = length(each.value.sign_keys) > 0 ? [1] : []
    content {
      sid       = "SignWithOwnKeysOnly"
      effect    = "Allow"
      actions   = ["kms:Sign", "kms:GetPublicKey"]
      resources = [for k in each.value.sign_keys : local.key_arns[k]]
    }
  }

  dynamic "statement" {
    for_each = length(each.value.pubkey_keys) > 0 ? [1] : []
    content {
      sid       = "ReadPublicKeysOnly"
      effect    = "Allow"
      actions   = ["kms:GetPublicKey"]
      resources = [for k in each.value.pubkey_keys : local.key_arns[k]]
    }
  }

  dynamic "statement" {
    for_each = toset(each.value.unwrap)
    content {
      sid       = local.unwrap_statement[statement.key].sid
      effect    = "Allow"
      actions   = ["kms:Decrypt"]
      resources = [local.key_arns[statement.key]]
      condition {
        test     = "StringEquals"
        variable = "kms:EncryptionContext:app"
        values   = ["glassbox"]
      }
      condition {
        test     = "StringEquals"
        variable = "kms:EncryptionContext:purpose"
        values   = [local.unwrap_statement[statement.key].purpose]
      }
    }
  }

  # Optional, gateway only (SMS_PROVIDER=aws-sns). Direct-to-phone publishes have no ARN to scope to,
  # so the allow is on "*" and a deny on every topic ARN leaves SMS as the only thing it can publish.
  dynamic "statement" {
    for_each = var.sms_enabled && each.key == "gateway" ? ["allow", "deny"] : []
    content {
      sid       = statement.value == "allow" ? "PublishSmsDirect" : "NeverPublishToTopics"
      effect    = statement.value == "allow" ? "Allow" : "Deny"
      actions   = ["sns:Publish"]
      resources = statement.value == "allow" ? ["*"] : ["arn:${local.partition}:sns:*:*:*"]
    }
  }

  statement {
    sid       = "ReadOwnSecretsOnly"
    effect    = "Allow"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [for s in each.value.secrets : local.secret_arns[s]]
  }
}

resource "aws_iam_policy" "service" {
  for_each = local.services

  name        = "${var.name_prefix}-${each.key}"
  description = "glassbox ${var.environment} ${each.key}: sign with its own KMS keys, read its own secrets"
  policy      = data.aws_iam_policy_document.service[each.key].json
  tags        = local.tags
}

data "aws_iam_policy_document" "irsa_trust" {
  for_each = local.irsa_services

  statement {
    effect  = "Allow"
    actions = ["sts:AssumeRoleWithWebIdentity"]
    principals {
      type        = "Federated"
      identifiers = [var.oidc_provider_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "${local.oidc_url}:sub"
      values   = ["system:serviceaccount:${var.k8s_namespace}:${each.value}"]
    }
    condition {
      test     = "StringEquals"
      variable = "${local.oidc_url}:aud"
      values   = ["sts.amazonaws.com"]
    }
  }
}

resource "aws_iam_role" "service" {
  for_each = local.irsa_services

  name               = "${var.name_prefix}-${each.key}"
  description        = "glassbox ${var.environment} ${each.key} (IRSA: ${var.k8s_namespace}/${each.value})"
  assume_role_policy = data.aws_iam_policy_document.irsa_trust[each.key].json
  tags               = local.tags
}

resource "aws_iam_role_policy_attachment" "service" {
  for_each = local.irsa_services

  role       = aws_iam_role.service[each.key].name
  policy_arn = aws_iam_policy.service[each.key].arn
}

# ---- one-time operator policy -------------------------------------------------------------------
# For the person who runs `keyctl wrap-vault-key`, `keyctl wrap-charity-seed` and `keyctl did/address`
# once per environment. GenerateDataKey is limited to the matching encryption context; GetPublicKey is
# scoped to the actual key ARNs. Attach it (operator_role_names) for the wrap, then remove it.

data "aws_iam_policy_document" "wrap_once" {
  statement {
    sid       = "WrapVaultKeyOnce"
    effect    = "Allow"
    actions   = ["kms:GenerateDataKey"]
    resources = [local.key_arns["vault"]]
    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:purpose"
      values   = ["vault"]
    }
  }

  statement {
    sid       = "WrapCharitySeedOnce"
    effect    = "Allow"
    actions   = ["kms:GenerateDataKey"]
    resources = [local.key_arns["charity-wrap"]]
    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:purpose"
      values   = ["charity-root-seed"]
    }
  }

  statement {
    sid       = "DeriveIdentities"
    effect    = "Allow"
    actions   = ["kms:GetPublicKey"]
    resources = values(local.key_arns)
  }
}

resource "aws_iam_policy" "wrap_once" {
  name        = "${var.name_prefix}-wrap-once"
  description = "glassbox ${var.environment}: run keyctl wrap-vault-key / wrap-charity-seed / did / address once, then detach"
  policy      = data.aws_iam_policy_document.wrap_once.json
  tags        = local.tags
}

resource "aws_iam_role_policy_attachment" "wrap_once" {
  for_each = toset(var.operator_role_names)

  role       = each.value
  policy_arn = aws_iam_policy.wrap_once.arn
}
