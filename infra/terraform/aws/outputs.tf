output "key_arns" {
  description = "ARN of every KMS key, by name."
  value       = local.key_arns
}

output "key_aliases" {
  description = "Alias of every KMS key, by name. Use these as the GLASSBOX_<ROLE>_KMS_KEY / ME_*_KMS_KEY values."
  value = merge(
    { for k, v in aws_kms_alias.signing : k => v.name },
    { for k, v in aws_kms_alias.wrap : k => v.name },
  )
}

output "service_env" {
  description = "Environment variable to alias, for infra/k8s/config.yaml (key ids are not secret)."
  value = merge({
    GLASSBOX_KEY_PROVIDER      = "aws-kms"
    GLASSBOX_LOG_KMS_KEY       = aws_kms_alias.signing["log"].name
    GLASSBOX_API_KMS_KEY       = aws_kms_alias.signing["api"].name
    GLASSBOX_RULES_KMS_KEY     = aws_kms_alias.signing["rules"].name
    GLASSBOX_GATEWAY_KMS_KEY   = aws_kms_alias.signing["gateway"].name
    GLASSBOX_PAYOUT_KMS_KEY    = aws_kms_alias.signing["payout"].name
    GLASSBOX_ANCHOR_KMS_KEY    = aws_kms_alias.signing["anchor"].name
    GLASSBOX_VAULT_KMS_KEY     = aws_kms_alias.wrap["vault"].name
    GLASSBOX_CHARITY_KMS_KEY   = aws_kms_alias.wrap["charity-wrap"].name
    ME_OPERATOR_KMS_KEY        = aws_kms_alias.signing["me-operator"].name
    ME_AGENT_KMS_KEY           = aws_kms_alias.signing["me-agent"].name
    ME_ADMIN_KMS_KEY           = aws_kms_alias.signing["me-admin"].name
    ME_FUNDER_KMS_KEY          = aws_kms_alias.signing["me-funder"].name
    GLASSBOX_CHAINSYNC_KMS_KEY = aws_kms_alias.signing["chainsync"].name
    GLASSBOX_SECRETS_PROVIDER  = "aws-secretsmanager"
    INTERNAL_TOKEN_SECRET_ID   = aws_secretsmanager_secret.this["internal-token"].arn
    STAFF_TOKEN_SECRET_ID      = aws_secretsmanager_secret.this["staff-token"].arn
    DATABASE_URL_SECRET_ID     = aws_secretsmanager_secret.this["database-url"].arn
    PAYOUT_TOKEN_SECRET_ID     = aws_secretsmanager_secret.this["payout-token"].arn
    DONATION_TOKEN_SECRET_ID   = aws_secretsmanager_secret.this["donation-token"].arn
    },
    # only when the API role may sign as the treasury admin (var.dashboard_treasury_controls)
    # the gateway's payout provider credentials (var.payout_providers)
    { for k, e in local.provider_secrets : "${e}_SECRET_ID" => aws_secretsmanager_secret.this[k].arn },
    # the cache URL secret (var.valkey_enabled); set VALKEY_ENABLED=1 yourself once the secret has its value
    var.valkey_enabled ? { VALKEY_URL_SECRET_ID = aws_secretsmanager_secret.valkey_url[0].arn } : {},
    # the NATS URL secret (var.nats_enabled); set NATS_ENABLED=1 yourself once the secret has its value
    var.nats_enabled ? { NATS_URL_SECRET_ID = aws_secretsmanager_secret.nats_url[0].arn } : {},
    var.dashboard_treasury_controls ? { ME_TREASURY_ADMIN_KMS_KEY = aws_kms_alias.signing["me-treasury-admin"].name } : {}
  )
}

output "secret_arns" {
  description = "ARN of every Secrets Manager secret shell, by name. Set their values out of band (aws secretsmanager put-secret-value)."
  value       = local.secret_arns
}

output "service_role_arns" {
  description = "IRSA role ARN per service, including one per agent (agent-intake, agent-payout, agent-support, agent-payout-reader) that is listed in service_accounts. Annotate the Kubernetes service account with eks.amazonaws.com/role-arn. Empty when oidc_provider_arn is null."
  value       = { for k, v in aws_iam_role.service : k => v.arn }
}

output "service_policy_arns" {
  description = "Least-privilege IAM policy ARN per service (and per agent role: agent-<role>), whether or not a role was created for it."
  value       = { for k, v in aws_iam_policy.service : k => v.arn }
}

output "wrap_once_policy_arn" {
  description = "Policy for the one-time keyctl wrap commands; attach it to the operator's role, wrap, then detach."
  value       = aws_iam_policy.wrap_once.arn
}

output "keyctl_did_commands" {
  description = "Run these once (AWS_REGION set, an identity allowed kms:GetPublicKey) to get each Ed25519 key's did:key: the DIDs for the log's LOG_ALLOWED_SIGNERS (bind each to its record types: see the log_allowed_signer_types output) and the anchor's LOG_SIGNER_DID come from them. The charity key is left out: CHARITY_DID is printed by keyctl wrap-charity-seed."
  value = [
    for k in sort(keys(local.ed25519_keys)) :
    "go run glassbox/lib/kms/cmd/keyctl did --key ${aws_kms_alias.signing[k].name}" if k != "charity"
  ]
}

output "log_allowed_signer_types" {
  description = "The record types each signing key may append. Write LOG_ALLOWED_SIGNERS as comma-separated <did>=<types joined by |> entries from this table (the DID from keyctl_did_commands; the charity DID from wrap-charity-seed). The log refuses any other type from that key, and refuses a bare DID."
  value = {
    api       = ["donation.received", "appeal.opened", "appeal.resolved", "payout.resolution"]
    rules     = ["case.decision"]
    gateway   = ["agent.action", "gateway.block"]
    payout    = ["payout.sent"]
    anchor    = ["checkpoint.anchor"]
    chainsync = ["treasury.admin"]
    inference = ["inference.receipt"]
    publisher = ["model.manifest"]
    charity   = ["delegation.grant", "delegation.revoke"]
  }
}

output "keyctl_address_commands" {
  description = "Run these once to get each chain account's address; replace <bech32 prefix> with the ME chain's prefix (ME_BECH32_PREFIX)."
  value = [
    for k in sort(keys(local.secp256k1_keys)) :
    "go run glassbox/lib/kms/cmd/keyctl address --key ${aws_kms_alias.signing[k].name} --prefix <bech32 prefix>"
  ]
}

output "keyctl_wrap_commands" {
  description = "Run each ONCE per environment and store the printed ciphertext (GLASSBOX_VAULT_KEY_CIPHERTEXT, GLASSBOX_CHARITY_SEED_CIPHERTEXT). Running again creates a different key."
  value = [
    "go run glassbox/lib/kms/cmd/keyctl wrap-vault-key --key ${aws_kms_alias.wrap["vault"].name}",
    "go run glassbox/lib/kms/cmd/keyctl wrap-charity-seed --key ${aws_kms_alias.wrap["charity-wrap"].name}",
  ]
}

output "valkey_primary_endpoint" {
  description = "Primary endpoint of the Valkey cache, or null when valkey_enabled is false. The URL to store in the valkey-url secret is rediss://:<AUTH_TOKEN>@<this>:6379."
  value       = var.valkey_enabled ? aws_elasticache_replication_group.valkey[0].primary_endpoint_address : null
}

output "valkey_url_secret_arn" {
  description = "Secret shell that holds VALKEY_URL, or null when valkey_enabled is false. Terraform never sets its value."
  value       = var.valkey_enabled ? aws_secretsmanager_secret.valkey_url[0].arn : null
}

output "nats_url_secret_arn" {
  description = "Secret shell that holds NATS_URL, or null when nats_enabled is false. Terraform never sets its value."
  value       = var.nats_enabled ? aws_secretsmanager_secret.nats_url[0].arn : null
}

output "agent_env" {
  description = "Per agent role, the environment of THAT agent only (outside this repository): its own token secret, plus INTERNAL_TOKEN_SECRET_ID only for roles in agent_internal_token_roles. Never give an agent another role's variables."
  value = {
    for r in var.agent_token_roles : r => merge(
      { GLASSBOX_SECRETS_PROVIDER = "aws-secretsmanager" },
      { "GLASSBOX_${upper(r)}_TOKEN_SECRET_ID" = aws_secretsmanager_secret.this["agent-${r}-token"].arn },
      contains(var.agent_internal_token_roles, r) ? { INTERNAL_TOKEN_SECRET_ID = aws_secretsmanager_secret.this["internal-token"].arn } : {}
    )
  }
}
