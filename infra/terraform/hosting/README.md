# Hosting: network, PostgreSQL, EKS, ECR

The runtime platform for Glassbox on AWS. It creates where things run; the keys, roles and secret shells are in
[`../aws`](../aws) and the workloads are in [`../../k8s`](../../k8s). The whole picture, with the order to stand it up, is
[`docs/hosting.md`](../../../docs/hosting.md).

> **Status: formatted and validated, NOT planned and NOT applied.** `terraform fmt -check -recursive infra/terraform` and
> `terraform init -backend=false && terraform validate` pass against hashicorp/aws (the same provider cache as `../aws`). `validate`
> checks syntax and the provider schema only. No AWS account was used, `plan` and `apply` were never run, and nothing here has
> created a cluster or a database. Expect to fix things the first time a real `plan` runs (quotas, AZ availability, add-on
> versions, the Kubernetes version you pick).

## What it creates

| Area | Resources |
|---|---|
| Network | VPC; `az_count` (2 or 3) public and private /20 subnets; internet gateway; NAT as `nat_gateway_mode` = `single` (default), `one_per_az` or `none`; a free S3 gateway endpoint; the default security group stripped of all rules; VPC flow logs to an encrypted CloudWatch log group. |
| Database | RDS PostgreSQL in the private subnets only (`publicly_accessible = false`), gp3, storage encrypted with KMS, Multi-AZ on by default (`db_multi_az`), 14-day backups, deletion protection, final snapshot, `rds.force_ssl = 1`, slow-query and connection logging, Performance Insights, enhanced monitoring, CloudWatch log exports. `manage_master_user_password = true`: RDS generates the master password and keeps it in a Secrets Manager secret it owns, so no password is in configuration or state. The security group allows 5432 only from the EKS cluster security group. `prevent_destroy` is on. |
| Cluster | EKS with the private API endpoint and, only if you give `cluster_public_access_cidrs`, a public endpoint limited to those CIDRs; secrets encrypted with KMS; all control-plane log types to an encrypted log group; a managed node group in the private subnets (launch template: IMDSv2 required, hop limit 1 so pods cannot use the node role, encrypted gp3 root); add-ons vpc-cni (NetworkPolicy enforcement on), kube-proxy, coredns and the EBS CSI driver (with its IRSA role) for the PersistentVolumeClaims. |
| IRSA | The cluster's IAM OIDC provider. Its ARN is the `oidc_provider_arn` that `../aws` takes. |
| Registry | One ECR repository per service (`api gateway log anchor chainsync web`, as `<name_prefix>/<service>`): scan on push, immutable tags, KMS encryption, a lifecycle policy. |
| Keys | One symmetric KMS key for data at rest (created, rotation on, `prevent_destroy`) unless you pass `kms_key_arn`. These are not the application's signing keys; those are in `../aws`. |

## Wiring to `../aws`

```hcl
module "hosting" {
  source          = "./infra/terraform/hosting"
  environment     = "prod"
  cluster_version = "1.34"                       # required, no default: pick a current supported version
  cluster_public_access_cidrs = ["203.0.113.4/32"]  # empty (default) = API reachable from inside the VPC only
}

module "glassbox_aws" {
  source                 = "./infra/terraform/aws"
  environment            = "prod"
  oidc_provider_arn      = module.hosting.oidc_provider_arn   # the IRSA trust is built from this
  k8s_namespace          = module.hosting.k8s_namespace
  key_administrator_arns = ["arn:aws:iam::<account>:role/<terraform-role>", "arn:aws:iam::<account>:role/<break-glass>"]
}
```

`../aws` derives the provider host (`oidc.eks.<region>.amazonaws.com/id/<id>`) from the ARN and pins each role to
`system:serviceaccount:<k8s_namespace>:<service account>` with audience `sts.amazonaws.com`. The `oidc_issuer_url` output
is the same value with `https://` in front, for reference. The two modules are separate roots: apply `hosting` first (the
ARN must exist), then `aws`. They can also be run as two directories with the ARN copied across.

## Defaults and sizes (starting points, not measurements)

| Variable | Default | Why |
|---|---|---|
| `nat_gateway_mode` | `single` | cheapest egress; one AZ failure loses egress for all. Use `one_per_az` for production. |
| `db_instance_class` | `db.t4g.medium` | 2 vCPU, 4 GiB. A guess for a small pilot. |
| `db_multi_az` | `true` | the database holds case state and the encrypted recipient vault. Turn off for staging. |
| `db_allocated_storage_gb` / max | 50 / 200 | autoscaling on. |
| `db_backup_retention_days` | 14 | point-in-time recovery window; 1 to 35 allowed. |
| `node_instance_types` | `t3.large` | 2 vCPU, 8 GiB, 2 to 4 nodes. The services request very little; the nodes also carry kube-system. |
| `cluster_public_access_cidrs` | `[]` | private API only. |
| `log_retention_days` | 90 | |

## Safeguards and sharp edges

- `prevent_destroy` is on the database and the created KMS key. `terraform destroy` will therefore refuse; that is intended. To
  retire an environment, remove the lifecycle block deliberately, in a reviewed change.
- The generated master credentials are for creating the application's database role; do not give them to the services. Create a
  non-superuser role (so row-level security applies), build its URL, and put it in the `database-url` secret from `../aws`.
- If you pass your own `kms_key_arn`, its key policy must allow CloudWatch Logs (`logs.<region>.amazonaws.com`) to use it or the
  log groups will not create, and the account must be able to create ECR and EBS grants on it.
- `cluster_version` and the add-on versions are not pinned here (add-ons use the version EKS defaults to). Pin them once you
  have a working cluster.

## Not covered

CloudTrail, GuardDuty, Config, alarms and dashboards; WAF and the load balancer or ingress controller itself (the Ingress in
`infra/k8s` assumes ingress-nginx and cert handling you install); DNS and certificates; a bastion or VPN for the private
endpoint; VPC interface endpoints (for `nat_gateway_mode = none`); a cluster autoscaler; backup copies to another region or
account; remote Terraform state (configure a backend yourself, with encryption and locking).
