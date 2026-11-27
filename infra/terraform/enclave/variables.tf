variable "name_prefix" {
  description = "Prefix for resource names."
  type        = string
  default     = "glassbox-enclave"
}

variable "vpc_id" {
  description = "VPC for the parent instance's security group."
  type        = string
}

variable "subnet_id" {
  description = "Subnet for the parent instance (only used when create_instance is true; the launch template leaves the subnet to the caller)."
  type        = string
  default     = null
}

variable "ami_id" {
  description = "AMI of the parent instance: Linux, on which the Nitro Enclaves CLI (aws-nitro-enclaves-cli) is installed. Required: this module does not pick an image for you."
  type        = string
}

variable "instance_type" {
  description = <<-EOT
    Parent instance type. It must be one of the Nitro-based types AWS lists for Nitro Enclaves
    (https://docs.aws.amazon.com/enclaves/latest/user/nitro-enclave.html#nitro-enclave-reqs); for example
    m6i.large is excluded and m6i.xlarge is listed. With multithreading the parent keeps at least 2 vCPUs
    (https://docs.aws.amazon.com/enclaves/latest/user/cmd-nitro-run-enclave.html), so 4 vCPUs leave 2 for the enclave.
  EOT
  type        = string
  default     = "m6i.xlarge"
}

variable "root_volume_gb" {
  description = "Size of the parent's encrypted root volume. The enclave image (.eif) is built and stored here."
  type        = number
  default     = 30
}

variable "create_instance" {
  description = "Also launch one instance from the launch template. Off by default: the launch template alone creates nothing that runs."
  type        = bool
  default     = false
}

variable "proxy_client_security_group_ids" {
  description = <<-EOT
    Security groups allowed to reach the parent's inference proxy on proxy_port. Empty (the default) means the
    parent has NO inbound rules at all: the proxy then listens on 127.0.0.1 only and the agents must run on
    the parent itself, or you reach it through SSM port forwarding. Add the agents' security group here if they
    run elsewhere, and change PROXY_HOST on the parent from 127.0.0.1.
  EOT
  type        = list(string)
  default     = []
}

variable "proxy_port" {
  description = "TCP port of enclave/glassbox_enclave/proxy.py on the parent (PROXY_PORT)."
  type        = number
  default     = 8088
}

variable "egress_https_cidrs" {
  description = <<-EOT
    Where the parent may open HTTPS (443): package mirrors, ECR, SSM, the Glassbox API. The enclave itself has no
    network at all (AWS: "no persistent storage, interactive access, or external networking"). Tighten this to VPC
    endpoints and the API's address where you can.
  EOT
  type        = list(string)
  default     = ["0.0.0.0/0"]
}

variable "enclave_cpu_count" {
  description = "vCPUs reserved for enclaves (nitro_enclaves allocator). Even when multithreading is on."
  type        = number
  default     = 2
}

variable "enclave_memory_mib" {
  description = "Memory reserved for enclaves in MiB. Must hold the enclave image's weights plus working memory."
  type        = number
  default     = 4096
}

variable "user_data_base64" {
  description = "Optional base64 cloud-init for the parent. Installing aws-nitro-enclaves-cli and configuring /etc/nitro_enclaves/allocator.yaml (memory_mib, cpu_count) is yours to do: see enclave/README.md."
  type        = string
  default     = null
}

# ---- the KMS example ----

variable "allowed_pcr0" {
  description = "PCR0 (enclave image measurement, SHA-384, 96 hex characters) of the published enclave image: the value nitro-cli build-enclave prints and the model manifest's attestation_policy.pcr0. Required for the KMS key policy; leave null to skip the KMS example."
  type        = string
  default     = null

  validation {
    condition     = var.allowed_pcr0 == null || can(regex("^[0-9a-fA-F]{96}$", var.allowed_pcr0))
    error_message = "allowed_pcr0 must be 96 hex characters (a SHA-384 PCR)."
  }
}

variable "allowed_pcr1" {
  description = "Optional PCR1 (kernel and boot ramfs) to require as well."
  type        = string
  default     = null

  validation {
    condition     = var.allowed_pcr1 == null || can(regex("^[0-9a-fA-F]{96}$", var.allowed_pcr1))
    error_message = "allowed_pcr1 must be 96 hex characters."
  }
}

variable "allowed_pcr2" {
  description = "Optional PCR2 (application) to require as well."
  type        = string
  default     = null

  validation {
    condition     = var.allowed_pcr2 == null || can(regex("^[0-9a-fA-F]{96}$", var.allowed_pcr2))
    error_message = "allowed_pcr2 must be 96 hex characters."
  }
}

variable "allowed_pcr8" {
  description = "Optional PCR8 (the certificate that signed the image; only present when built with --signing-certificate). Pinning it lets you rebuild the image under the same signing identity without changing the key policy, at the price of trusting whoever holds that signing key."
  type        = string
  default     = null

  validation {
    condition     = var.allowed_pcr8 == null || can(regex("^[0-9a-fA-F]{96}$", var.allowed_pcr8))
    error_message = "allowed_pcr8 must be 96 hex characters."
  }
}

variable "create_kms_key" {
  description = "Create a KMS key whose policy releases kms:Decrypt only to the measured enclave (requires allowed_pcr0). Off by default."
  type        = bool
  default     = false
}

variable "kms_key_arn" {
  description = "An existing KMS key whose Decrypt the parent role should be allowed to ask for. The KEY POLICY on that key still decides; this only adds the identity-side permission. Ignored when create_kms_key is true."
  type        = string
  default     = null
}

variable "key_admin_arns" {
  description = "IAM principals that administer the created KMS key (create_kms_key); empty means the account root. They can change the key policy, so they are part of the trusted base: whoever can call kms:PutKeyPolicy can remove the attestation condition."
  type        = list(string)
  default     = []
}

variable "tags" {
  description = "Tags on every resource."
  type        = map(string)
  default     = {}
}
