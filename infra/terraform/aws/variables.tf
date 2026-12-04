variable "name_prefix" {
  description = "Prefix for aliases, role names, policy names and secret names. Use one per environment in an account, for example glassbox or glassbox-staging."
  type        = string
  default     = "glassbox"
}

variable "environment" {
  description = "Environment label, for example prod or staging. Used in tags and descriptions."
  type        = string
}

variable "tags" {
  description = "Extra tags applied to every resource that supports them."
  type        = map(string)
  default     = {}
}

variable "key_administrator_arns" {
  description = <<-EOT
    IAM principals (role or user ARNs) that administer the KMS keys: the role Terraform runs as, and
    a break-glass role. They may create, disable and re-policy keys. They are NOT given kms:Sign or
    kms:Decrypt by this module. Everyone else is denied ScheduleKeyDeletion, DisableKey and
    PutKeyPolicy by the key policies. At least one is required; the identity that runs `terraform
    apply` must be in this list or later applies will be denied.
  EOT
  type        = list(string)

  validation {
    condition     = length(var.key_administrator_arns) > 0
    error_message = "key_administrator_arns must contain at least one principal (the role Terraform runs as)."
  }
}

variable "extra_signer_arns" {
  description = <<-EOT
    Principals allowed to call kms:Sign on a key in addition to the service roles this module creates,
    keyed by key name (log, api, rules, gateway, payout, anchor, inference, publisher, chainsync, charity,
    me-operator, me-agent, me-admin, me-funder, me-deployer, me-treasury-admin). Key policies deny kms:Sign to every other
    principal, so a key with no entry is usable only by its own service role (or by nobody, for the
    charity and me-deployer keys that no service uses). Example: the human who runs
    chainctl needs { "me-admin" = ["arn:aws:iam::<account>:role/<chain-admin>"] }.
  EOT
  type        = map(list(string))
  default     = {}
}

variable "oidc_provider_arn" {
  description = "ARN of the cluster's IAM OIDC provider (EKS: the 'OpenID Connect provider' of the cluster). Null creates no IRSA roles, only the policies."
  type        = string
  default     = null
}

variable "k8s_namespace" {
  description = "Kubernetes namespace of the Glassbox service accounts (the IRSA trust policy pins namespace and name)."
  type        = string
  default     = "glassbox"
}

variable "service_accounts" {
  description = <<-EOT
    Kubernetes service account name per service. A role is created only for services listed here (and
    only when oidc_provider_arn is set). log, api, gateway, anchor and chainsync run in infra/k8s; inference,
    publisher and the agents are outside this repository, so they get a role only if you add them. Each agent
    role has its OWN key, agent-<role> (underscores become dashes), and its own role that reads only its own
    token: { inference = "glassbox-inference", publisher = "glassbox-publisher",
    agent-intake = "glassbox-agent-intake", agent-payout = "glassbox-agent-payout",
    agent-support = "glassbox-agent-support", agent-payout-reader = "glassbox-agent-payout-reader" }.
    Keys that match no service are ignored.
  EOT
  type        = map(string)
  default = {
    log     = "glassbox-log"
    api     = "glassbox-api"
    gateway = "glassbox-gateway"
    anchor  = "glassbox-anchor"
    # chainsync (services/chainsync) is deployed by infra/k8s/chainsync.yaml.
    chainsync = "glassbox-chainsync"
  }
}

variable "agent_token_roles" {
  description = "Agent roles whose Biscuit bearer token gets a Secrets Manager secret shell (GLASSBOX_<ROLE>_TOKEN_SECRET_ID for the Python agents) and, each, an IAM policy (and, if listed in service_accounts, an IRSA role) that reads only that one token."
  type        = list(string)
  default     = ["intake", "payout", "support", "payout_reader"]
}

variable "agent_internal_token_roles" {
  description = <<-EOT
    Agent roles that may ALSO read the shared internal-token. Default: intake only. Reason (agents/glassbox_agents):
    the payout, payout_reader and support agents talk only to the gateway with their own Biscuit token. The intake
    process records inference receipts (ReceiptSink / LogClient append to the log and POST /internal/receipts on the
    API) with INTERNAL_TOKEN. If you run the receipt sink in a separate process, set this to [] and give that process
    its own role. The internal token must never go to the payout role: the payout agent would then hold a credential
    that every internal service accepts.
  EOT
  type        = list(string)
  default     = ["intake"]

  validation {
    condition     = !contains(var.agent_internal_token_roles, "payout") && !contains(var.agent_internal_token_roles, "payout_reader")
    error_message = "agent_internal_token_roles must not include payout or payout_reader: the payout agent's role never reads internal-token."
  }
}

variable "secret_recovery_window_days" {
  description = "Recovery window when a secret is deleted (7 to 30)."
  type        = number
  default     = 30
}

variable "operator_role_names" {
  description = "Names of IAM roles of the people who run the one-time `keyctl wrap-*` commands. They receive the wrap-once policy (GenerateDataKey with the encryption-context condition, GetPublicKey on the keys). Remove them after the ciphertexts exist."
  type        = list(string)
  default     = []
}

variable "payout_providers" {
  description = <<-EOT
    Mobile-money providers the gateway pays through, so their credentials get Secrets Manager secret SHELLS and the
    gateway role may read exactly those (never any other service). Any of: paystack, flutterwave, mpesa, mtn. Empty
    (the default) creates none. Set each value out of band (aws secretsmanager put-secret-value); the service_env output
    gains the matching <NAME>_SECRET_ID variables for the gateway.
  EOT
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for p in var.payout_providers : contains(["paystack", "flutterwave", "mpesa", "mtn"], p)])
    error_message = "payout_providers may contain only paystack, flutterwave, mpesa and mtn."
  }
}

variable "dashboard_treasury_controls" {
  description = <<-EOT
    Let the API role sign treasury administration (pause, delays, ME ID policy, sweeps) with the me-treasury-admin
    key, for the dashboard's two-administrator controls (docs/treasury-controls.md). Off by default, and it is a
    deliberate trade: ON puts the rules key (it signs every payout approval) and the treasury admin key in ONE role,
    so a compromise of the API can both approve payouts and change the treasury's rules, and the two-person rule is
    then enforced by the API alone, not by KMS or the chain. OFF, the API role cannot sign as the treasury admin:
    administrators use `chainctl treasury ...` on their own machines (or the multisig), and the dashboard shows
    state but cannot sign.
  EOT
  type        = bool
  default     = false
}

variable "sms_enabled" {
  description = <<-EOT
    Allow the gateway role to publish SMS through Amazon SNS (SMS_PROVIDER=aws-sns). Off by default so the
    gateway policy is unchanged unless you opt in. SNS cannot scope direct-to-phone publishes by resource,
    so the statement is sns:Publish on "*" plus an explicit deny of sns:Publish on every topic ARN: the
    gateway can send SMS and cannot publish to topics. Set an SNS monthly SMS spend limit in the account
    (and SMS_ALLOWED_PREFIXES on the gateway) as the real cost bound.
  EOT
  type        = bool
  default     = false
}

# ---- Valkey (optional cache, docs/valkey.md) ----

variable "valkey_enabled" {
  description = "Create an ElastiCache for Valkey replication group for the optional cache (docs/valkey.md), a secret shell for its URL, and let the API and gateway read that secret. Off by default: nothing needs the cache."
  type        = bool
  default     = false
}

variable "valkey_vpc_id" {
  description = "VPC of the cache. Required when valkey_enabled."
  type        = string
  default     = null
}

variable "valkey_subnet_ids" {
  description = "Private subnets for the cache, in at least two availability zones when valkey_node_count is more than 1. Required when valkey_enabled."
  type        = list(string)
  default     = []
}

variable "valkey_client_security_group_ids" {
  description = "Security groups allowed to reach the cache on 6379: the ones the API and gateway pods (or their nodes) run in. No CIDR is ever opened. Required when valkey_enabled."
  type        = list(string)
  default     = []
}

variable "valkey_auth_token_secret_id" {
  description = <<-EOT
    ARN or name of an EXISTING Secrets Manager secret whose value is the cache's AUTH token (16 to 128
    printable characters, none of @ " /). Create it yourself first, for example:
      aws secretsmanager create-secret --name glassbox/prod/valkey-auth-token --secret-string "$(openssl rand -hex 32)"
    Terraform reads it as an ephemeral value and hands it to ElastiCache as a write-only argument, so
    the token is never in the configuration or the state. Required when valkey_enabled.
  EOT
  type        = string
  default     = null
}

variable "valkey_auth_token_version" {
  description = "Increase this to make Terraform send the AUTH token again after you rotate the secret (write-only arguments are not compared with the state)."
  type        = number
  default     = 1
}

variable "valkey_node_type" {
  description = "ElastiCache node type. A cache for hashes and counters is small."
  type        = string
  default     = "cache.t4g.small"
}

variable "valkey_node_count" {
  description = "Nodes in the group: 1 is a single node, 2 or more adds replicas with automatic failover across zones."
  type        = number
  default     = 2

  validation {
    condition     = var.valkey_node_count >= 1 && var.valkey_node_count <= 6
    error_message = "valkey_node_count must be from 1 to 6."
  }
}

variable "valkey_engine_version" {
  description = "Valkey engine version."
  type        = string
  default     = "8.0"
}

# ---- NATS JetStream events (optional, docs/nats.md) ----

variable "nats_enabled" {
  description = "Create a secret shell for the NATS server URL (NATS_URL_SECRET_ID) and let the API, gateway and log read it, for the optional event notifications (docs/nats.md). AWS has no managed NATS: use Synadia Cloud or run NATS yourself (the official Helm chart); this module only holds the URL. Off by default."
  type        = bool
  default     = false
}
