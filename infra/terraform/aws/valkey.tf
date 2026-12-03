# The optional Valkey cache (docs/valkey.md) on ElastiCache. Everything here is created only when
# var.valkey_enabled is true.
#
# The cache holds nothing that matters: revoked-token hashes and rate-limit counters, both rebuilt by
# the services, so there is no snapshot and no prevent_destroy. What protects it:
#   - it sits in private subnets and only the client security groups can reach port 6379;
#   - TLS in transit and encryption at rest are on;
#   - an AUTH token is required. The token is read from a Secrets Manager secret you create, as an
#     ephemeral value, and sent as a write-only argument: it is never in this configuration or the state.
#
# After the first apply, put the connection URL in the "valkey-url" secret shell this module creates
# (the endpoint is in the outputs; the token is the one you created):
#
#   aws secretsmanager put-secret-value --secret-id <valkey_url_secret_arn output> \
#     --secret-string "rediss://:<AUTH_TOKEN>@<valkey_primary_endpoint output>:6379"
#
# then set VALKEY_ENABLED=1 in infra/k8s/config.yaml. The services read VALKEY_URL_SECRET_ID (it is in
# the service_env output).

ephemeral "aws_secretsmanager_secret_version" "valkey_auth" {
  count     = var.valkey_enabled ? 1 : 0
  secret_id = var.valkey_auth_token_secret_id
}

resource "aws_elasticache_subnet_group" "valkey" {
  count      = var.valkey_enabled ? 1 : 0
  name       = "${var.name_prefix}-${var.environment}-valkey"
  subnet_ids = var.valkey_subnet_ids
  tags       = local.tags
}

resource "aws_security_group" "valkey" {
  count       = var.valkey_enabled ? 1 : 0
  name        = "${var.name_prefix}-${var.environment}-valkey"
  description = "Glassbox Valkey cache: port 6379 from the API and gateway only"
  vpc_id      = var.valkey_vpc_id
  tags        = merge(local.tags, { Name = "${var.name_prefix}-${var.environment}-valkey" })

  # The cache makes no outbound calls, so there is no egress rule (Terraform removes AWS's allow-all).
  lifecycle {
    precondition {
      condition     = var.valkey_vpc_id != null && length(var.valkey_subnet_ids) > 0 && length(var.valkey_client_security_group_ids) > 0 && var.valkey_auth_token_secret_id != null
      error_message = "valkey_enabled needs valkey_vpc_id, valkey_subnet_ids, valkey_client_security_group_ids and valkey_auth_token_secret_id."
    }
  }
}

resource "aws_vpc_security_group_ingress_rule" "valkey" {
  for_each = var.valkey_enabled ? toset(var.valkey_client_security_group_ids) : toset([])

  security_group_id            = aws_security_group.valkey[0].id
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 6379
  to_port                      = 6379
  description                  = "Valkey from a Glassbox client group"
}

resource "aws_elasticache_replication_group" "valkey" {
  count = var.valkey_enabled ? 1 : 0

  replication_group_id = "${var.name_prefix}-${var.environment}-valkey"
  description          = "Glassbox ${var.environment}: optional cache for revocation and rate limits (docs/valkey.md)"
  engine               = "valkey"
  engine_version       = var.valkey_engine_version
  node_type            = var.valkey_node_type
  port                 = 6379

  num_cache_clusters         = var.valkey_node_count
  automatic_failover_enabled = var.valkey_node_count > 1
  multi_az_enabled           = var.valkey_node_count > 1

  subnet_group_name  = aws_elasticache_subnet_group.valkey[0].name
  security_group_ids = [aws_security_group.valkey[0].id]

  transit_encryption_enabled = true
  at_rest_encryption_enabled = true
  auth_token_wo              = ephemeral.aws_secretsmanager_secret_version.valkey_auth[0].secret_string
  auth_token_wo_version      = var.valkey_auth_token_version

  snapshot_retention_limit = 0 # a cache: nothing to restore
  apply_immediately        = false
  tags                     = local.tags
}
