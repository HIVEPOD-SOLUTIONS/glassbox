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
    publisher and agents are outside this repository, so they get a role only if you add them:
    { inference = "glassbox-inference", publisher = "glassbox-publisher", agents = "glassbox-agents" }.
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
  description = "Agent roles whose Biscuit bearer token gets a Secrets Manager secret shell (GLASSBOX_<ROLE>_TOKEN_SECRET_ID for the Python agents)."
  type        = list(string)
  default     = ["intake", "payout", "support", "payout_reader"]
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
