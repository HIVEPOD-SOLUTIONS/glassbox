output "vpc_id" {
  description = "VPC id."
  value       = aws_vpc.this.id
}

output "private_subnet_ids" {
  description = "Private subnet ids (nodes, database)."
  value       = [for s in aws_subnet.private : s.id]
}

output "public_subnet_ids" {
  description = "Public subnet ids (load balancers, NAT gateways)."
  value       = [for s in aws_subnet.public : s.id]
}

output "cluster_name" {
  description = "EKS cluster name. `aws eks update-kubeconfig --name <this>`."
  value       = aws_eks_cluster.this.name
}

output "cluster_endpoint" {
  description = "Kubernetes API endpoint."
  value       = aws_eks_cluster.this.endpoint
}

output "cluster_security_group_id" {
  description = "Cluster security group carried by the nodes (the database allows 5432 from it)."
  value       = aws_eks_cluster.this.vpc_config[0].cluster_security_group_id
}

# ---- what ../aws takes -------------------------------------------------------------------------

output "oidc_provider_arn" {
  description = "ARN of the cluster's IAM OIDC provider. Pass to ../aws as var.oidc_provider_arn: it builds the IRSA role trust (subject, audience) from it."
  value       = aws_iam_openid_connect_provider.cluster.arn
}

output "oidc_issuer_url" {
  description = "OIDC issuer URL of the cluster (https://oidc.eks.<region>.amazonaws.com/id/<id>). ../aws derives the same value, without the https:// prefix, from oidc_provider_arn."
  value       = aws_eks_cluster.this.identity[0].oidc[0].issuer
}

output "k8s_namespace" {
  description = "Namespace to pass to ../aws as var.k8s_namespace."
  value       = var.k8s_namespace
}

output "aws_module_inputs" {
  description = "The values to carry into ../aws."
  value = {
    oidc_provider_arn = aws_iam_openid_connect_provider.cluster.arn
    k8s_namespace     = var.k8s_namespace
  }
}

# ---- database -----------------------------------------------------------------------------------

output "db_endpoint" {
  description = "Database host:port."
  value       = aws_db_instance.this.endpoint
}

output "db_address" {
  description = "Database host name."
  value       = aws_db_instance.this.address
}

output "db_name" {
  description = "Initial database name."
  value       = aws_db_instance.this.db_name
}

output "db_master_secret_arn" {
  description = "Secrets Manager secret (owned by RDS) holding the generated master credentials as JSON. Use it to create the non-superuser application role; do not give it to the services."
  value       = aws_db_instance.this.master_user_secret[0].secret_arn
}

output "db_security_group_id" {
  description = "Security group of the database."
  value       = aws_security_group.db.id
}

# ---- registry and keys -------------------------------------------------------------------------

output "ecr_repository_urls" {
  description = "ECR repository URL per service. Push immutable tags (a git sha or a release); `latest` can be pushed once and never again."
  value       = { for k, v in aws_ecr_repository.service : k => v.repository_url }
}

output "kms_key_arn" {
  description = "Data-at-rest KMS key (created here or the one passed in)."
  value       = local.kms_key_arn
}

output "log_group_names" {
  description = "CloudWatch log groups this module created."
  value = {
    eks_cluster = aws_cloudwatch_log_group.cluster.name
    vpc_flow    = aws_cloudwatch_log_group.flow.name
  }
}
