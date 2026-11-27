variable "name_prefix" {
  description = "Prefix for resource names. Use one per environment in an account, for example glassbox or glassbox-staging."
  type        = string
  default     = "glassbox"
}

variable "environment" {
  description = "Environment label, for example prod or staging. Used in names and tags."
  type        = string
}

variable "tags" {
  description = "Extra tags applied to every resource that supports them."
  type        = map(string)
  default     = {}
}

# ---- network ------------------------------------------------------------------------------------

variable "vpc_cidr" {
  description = "CIDR of the VPC. Each subnet is a /20 carved from it (so use a /16 or larger)."
  type        = string
  default     = "10.0.0.0/16"
}

variable "availability_zones" {
  description = "AZ names to use. Null takes the first az_count available zones of the provider's region."
  type        = list(string)
  default     = null
}

variable "az_count" {
  description = "Number of AZs (and so of public and private subnets) when availability_zones is null. At least 2: RDS needs two for its subnet group, and Multi-AZ needs them."
  type        = number
  default     = 2

  validation {
    condition     = var.az_count >= 2 && var.az_count <= 3
    error_message = "az_count must be 2 or 3."
  }
}

variable "nat_gateway_mode" {
  description = <<-EOT
    How private subnets reach the internet (image pulls, the chain REST node, AWS APIs without an endpoint):
      single      one NAT gateway in the first AZ. Cheapest. If that AZ fails, every private subnet loses egress.
      one_per_az  one NAT gateway per AZ. Survives an AZ outage; costs one NAT per AZ.
      none        no NAT. Private subnets have no internet route. Nodes cannot pull from public registries or
                  reach the chain node unless you add VPC endpoints (ECR, STS, KMS, Secrets Manager, logs) yourself.
  EOT
  type        = string
  default     = "single"

  validation {
    condition     = contains(["single", "one_per_az", "none"], var.nat_gateway_mode)
    error_message = "nat_gateway_mode must be single, one_per_az or none."
  }
}

variable "flow_log_traffic_type" {
  description = "Traffic recorded by the VPC flow log: ALL, ACCEPT or REJECT."
  type        = string
  default     = "ALL"

  validation {
    condition     = contains(["ALL", "ACCEPT", "REJECT"], var.flow_log_traffic_type)
    error_message = "flow_log_traffic_type must be ALL, ACCEPT or REJECT."
  }
}

variable "log_retention_days" {
  description = "Retention of the CloudWatch log groups this module creates (EKS control plane, VPC flow logs). Must be a value CloudWatch accepts."
  type        = number
  default     = 90
}

# ---- encryption ---------------------------------------------------------------------------------

variable "kms_key_arn" {
  description = <<-EOT
    Symmetric KMS key used for RDS storage, Performance Insights, EKS secrets, EBS volumes, ECR and the CloudWatch
    log groups. Null creates one (rotation on, prevent_destroy on, 30-day deletion window) whose policy lets the
    account use it and lets CloudWatch Logs encrypt with it. A key you pass must already allow CloudWatch Logs
    (logs.<region>.amazonaws.com) to use it, or the log groups fail to create. This is NOT one of the signing keys
    in ../aws.
  EOT
  type        = string
  default     = null
}

# ---- database -----------------------------------------------------------------------------------

variable "db_engine_version" {
  description = "PostgreSQL version. A major version ('16') lets RDS pick its default minor; pin a minor for repeatable builds."
  type        = string
  default     = "16"
}

variable "db_parameter_family" {
  description = "Parameter group family matching db_engine_version, for example postgres16."
  type        = string
  default     = "postgres16"
}

variable "db_instance_class" {
  description = "RDS instance class. db.t4g.medium (2 vCPU, 4 GiB) is a starting point for a small deployment, not a measured size."
  type        = string
  default     = "db.t4g.medium"
}

variable "db_allocated_storage_gb" {
  description = "Initial storage in GiB (gp3)."
  type        = number
  default     = 50
}

variable "db_max_allocated_storage_gb" {
  description = "Storage autoscaling ceiling in GiB. Set equal to db_allocated_storage_gb to disable autoscaling."
  type        = number
  default     = 200
}

variable "db_multi_az" {
  description = "Run a synchronous standby in a second AZ. On by default: this database holds recipient data and case state. Turn off only for staging."
  type        = bool
  default     = true
}

variable "db_backup_retention_days" {
  description = "Automated backup retention (point-in-time recovery window), 1 to 35. Zero would disable backups and is refused."
  type        = number
  default     = 14

  validation {
    condition     = var.db_backup_retention_days >= 1 && var.db_backup_retention_days <= 35
    error_message = "db_backup_retention_days must be between 1 and 35."
  }
}

variable "db_backup_window" {
  description = "Daily backup window (UTC, hh:mm-hh:mm)."
  type        = string
  default     = "02:00-03:00"
}

variable "db_maintenance_window" {
  description = "Weekly maintenance window (UTC, ddd:hh:mm-ddd:hh:mm)."
  type        = string
  default     = "sun:04:00-sun:05:00"
}

variable "db_name" {
  description = "Name of the initial database."
  type        = string
  default     = "glassbox"
}

variable "db_master_username" {
  description = "Master user name. The password is generated by RDS and kept in Secrets Manager (manage_master_user_password); it is not in Terraform state as plaintext."
  type        = string
  default     = "glassbox_admin"
}

variable "db_deletion_protection" {
  description = "RDS deletion protection. Leave on; prevent_destroy is also set on the instance."
  type        = bool
  default     = true
}

variable "db_performance_insights" {
  description = "Enable Performance Insights (7-day retention is free)."
  type        = bool
  default     = true
}

# ---- cluster ------------------------------------------------------------------------------------

variable "cluster_version" {
  description = "Kubernetes version of the EKS cluster, for example 1.34. Required, with no default, because supported versions change; pick a current standard-support one."
  type        = string
}

variable "cluster_public_access_cidrs" {
  description = <<-EOT
    CIDRs allowed to reach the Kubernetes API over the public endpoint. Empty (the default) disables the public
    endpoint: the API is reachable only from inside the VPC (VPN, bastion or peered network). Never use 0.0.0.0/0
    for anything but a throwaway cluster.
  EOT
  type        = list(string)
  default     = []
}

variable "node_instance_types" {
  description = "Instance types of the managed node group. t3.large (2 vCPU, 8 GiB) is a starting point, not a measured size."
  type        = list(string)
  default     = ["t3.large"]
}

variable "node_ami_type" {
  description = "AMI type of the managed node group. Use AL2023_ARM_64_STANDARD with Graviton instance types, and build arm64 images."
  type        = string
  default     = "AL2023_x86_64_STANDARD"
}

variable "node_desired_size" {
  description = "Initial node count. Terraform ignores later changes to it so an autoscaler can own it."
  type        = number
  default     = 2
}

variable "node_min_size" {
  description = "Minimum nodes. Two keeps the stateless services' PodDisruptionBudgets satisfiable during a node drain."
  type        = number
  default     = 2
}

variable "node_max_size" {
  description = "Maximum nodes."
  type        = number
  default     = 4
}

variable "node_disk_size_gb" {
  description = "Root volume size of each node in GiB (gp3, encrypted)."
  type        = number
  default     = 50
}

variable "k8s_namespace" {
  description = "Namespace of the Glassbox workloads. The EBS CSI driver is unaffected; the IRSA roles in ../aws pin this namespace."
  type        = string
  default     = "glassbox"
}

# ---- registry -----------------------------------------------------------------------------------

variable "ecr_services" {
  description = "Services that get an ECR repository, named <name_prefix>/<service>."
  type        = list(string)
  default     = ["api", "gateway", "log", "anchor", "chainsync", "web"]
}

variable "ecr_max_image_count" {
  description = "Tagged images kept per repository by the lifecycle policy. Older ones expire. Untagged images expire after 14 days."
  type        = number
  default     = 100
}
