output "launch_template_id" {
  description = "Launch template of the enclave-enabled parent instance."
  value       = aws_launch_template.parent.id
}

output "parent_role_arn" {
  description = "IAM role of the parent instance (the principal the KMS key policy names)."
  value       = aws_iam_role.parent.arn
}

output "parent_security_group_id" {
  description = "Security group of the parent: no inbound unless proxy_client_security_group_ids is set."
  value       = aws_security_group.parent.id
}

output "instance_id" {
  description = "The parent instance, when create_instance is true."
  value       = try(aws_instance.parent[0].id, null)
}

output "kms_key_arn" {
  description = "The attestation-gated KMS key, when create_kms_key is true."
  value       = try(aws_kms_key.model[0].arn, null)
}

output "kms_key_policy_json" {
  description = "The example KMS key policy (Decrypt only inside the measured enclave), whether or not the key is created here. Null until allowed_pcr0 is set."
  value       = try(data.aws_iam_policy_document.enclave_key_policy[0].json, null)
}
