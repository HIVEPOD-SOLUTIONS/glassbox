# Secrets Manager secret SHELLS. This module creates the secrets and nothing inside them: no
# aws_secretsmanager_secret_version exists, so no secret value is ever in Terraform configuration or
# state. Set each value out of band, once, for example:
#
#   aws secretsmanager put-secret-value --secret-id <arn from the outputs> --secret-string "$(openssl rand -base64 32)"
#
# (DATABASE_URL is either the connection URL or an RDS-style JSON secret with host, port, dbname,
# username and password; see docs/kms.md.) Until a value is set, a service that reads the secret
# fails at start with an error naming its *_SECRET_ID variable.
#
# The secrets use the AWS-managed Secrets Manager key (aws/secretsmanager). Using a customer-managed
# key would need kms:Decrypt on it in every service policy; that option is not wired here.
# Rotation (a rotation Lambda or a manual put-secret-value) is also not configured here; services pick
# up a rotated value without a restart (see docs/kms.md).

locals {
  # The credentials each provider needs, by the environment variable the gateway reads (services/gateway/payout_config.go).
  provider_secret_env = {
    paystack    = ["PAYSTACK_SECRET_KEY"]
    flutterwave = ["FLW_SECRET_KEY", "FLW_WEBHOOK_HASH"]
    mpesa       = ["MPESA_CONSUMER_KEY", "MPESA_CONSUMER_SECRET", "MPESA_INITIATOR_PASSWORD", "MPESA_CALLBACK_SECRET", "MPESA_CERT_PEM"]
    mtn         = ["MTN_SUBSCRIPTION_KEY", "MTN_API_USER", "MTN_API_KEY"]
  }
  # secret name (lower case, dashes) => environment variable
  provider_secrets = { for e in flatten([for p in var.payout_providers : local.provider_secret_env[p]]) : lower(replace(e, "_", "-")) => e }

  secret_descriptions = merge(
    {
      "internal-token" = "INTERNAL_TOKEN: bearer shared by the log, API, gateway, anchor and the intake agent (INTERNAL_TOKEN_SECRET_ID)"
      "staff-token"    = "STAFF_TOKEN: the API's staff shared token (STAFF_TOKEN_SECRET_ID)"
      "database-url"   = "DATABASE_URL: PostgreSQL URL or RDS-style JSON secret for the API (DATABASE_URL_SECRET_ID)"
      "donation-token" = "DONATION_TOKEN: the only bearer that may record a gift when set, so the shared internal token cannot (DONATION_TOKEN_SECRET_ID)"
      "payout-token"   = "PAYOUT_TOKEN: the right to change payout state, held by the API and the gateway only, never the shared internal token (PAYOUT_TOKEN_SECRET_ID)"
    },
    { for k, e in local.provider_secrets : k => "${e}: payout provider credential for the gateway (${e}_SECRET_ID)" },
    { for r in var.agent_token_roles : "agent-${r}-token" => "Biscuit bearer token of the ${r} agent (GLASSBOX_${upper(r)}_TOKEN_SECRET_ID)" }
  )
}

resource "aws_secretsmanager_secret" "this" {
  for_each = local.secret_descriptions

  name                    = "${var.name_prefix}/${var.environment}/${each.key}"
  description             = each.value
  recovery_window_in_days = var.secret_recovery_window_days
  tags                    = merge(local.tags, { role = each.key })

  lifecycle {
    # The value is set out of band and not kept anywhere else; do not let a plan delete the shell.
    prevent_destroy = true
  }
}

# The cache URL secret is separate from the shells above because it does NOT have prevent_destroy:
# lifecycle settings cannot be conditional, and turning the cache off (valkey_enabled = false) must be able
# to remove it. Its value (the endpoint and the AUTH token) is easy to put back, unlike the others.
resource "aws_secretsmanager_secret" "valkey_url" {
  count = var.valkey_enabled ? 1 : 0

  name                    = "${var.name_prefix}/${var.environment}/valkey-url"
  description             = "VALKEY_URL: rediss:// URL of the cache, with its AUTH token, for the API and gateway (VALKEY_URL_SECRET_ID)"
  recovery_window_in_days = var.secret_recovery_window_days
  tags                    = merge(local.tags, { role = "valkey-url" })
}

# Likewise the NATS URL secret (var.nats_enabled): easy to put back, so no prevent_destroy. The URL may carry a
# password (nats://user:password@host:4222); a .creds file, if you use one, is mounted from a Kubernetes secret
# and named by NATS_CREDS_FILE (docs/nats.md).
resource "aws_secretsmanager_secret" "nats_url" {
  count = var.nats_enabled ? 1 : 0

  name                    = "${var.name_prefix}/${var.environment}/nats-url"
  description             = "NATS_URL: nats:// or tls:// URL of the NATS JetStream server, for the API, gateway and log (NATS_URL_SECRET_ID)"
  recovery_window_in_days = var.secret_recovery_window_days
  tags                    = merge(local.tags, { role = "nats-url" })
}

locals {
  # Every secret's ARN by name, the optional ones included when they exist.
  secret_arns = merge(
    { for k, v in aws_secretsmanager_secret.this : k => v.arn },
    var.valkey_enabled ? { "valkey-url" = aws_secretsmanager_secret.valkey_url[0].arn } : {},
    var.nats_enabled ? { "nats-url" = aws_secretsmanager_secret.nats_url[0].arn } : {},
  )
}
