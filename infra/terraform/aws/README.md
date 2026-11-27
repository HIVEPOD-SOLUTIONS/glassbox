# AWS side of Glassbox: KMS keys, Secrets Manager shells, IAM

This module creates what [`docs/kms.md`](../../../docs/kms.md) tells you to create by hand.

> **Status: formatted and validated, not planned, not applied.** `terraform fmt -check -recursive infra/terraform` and
> `terraform init -backend=false && terraform validate` pass (hashicorp/aws 6.74.0, 2026-11-27), so the attribute names, the
> `ECC_NIST_EDWARDS25519` key spec and the expressions are accepted by the real provider schema. `validate` never contacts AWS:
> no account was used, and `plan` and `apply` have **not** been run. What it cannot show, and what a reviewed `plan` must: how the
> key-policy `Deny` statements (the `aws:PrincipalArn` and encryption-context conditions) behave in AWS, and that each IAM policy
> grants exactly what `docs/kms.md` says. Commit `.terraform.lock.hcl`; never commit `.terraform/` (it is gitignored).

## What it creates

| Resource | Details |
|---|---|
| 10 Ed25519 KMS keys | `log`, `api`, `rules`, `gateway`, `payout`, `anchor`, `inference`, `publisher`, `chainsync`, `charity`. `key_usage = SIGN_VERIFY`, `customer_master_key_spec = ECC_NIST_EDWARDS25519` (use with `ED25519_SHA_512`). `charity` is provisioned for the future, unused today (the Biscuit root is the envelope-encrypted seed). |
| 5 secp256k1 KMS keys | `me-operator` (anchor), `me-agent` (gateway), `me-admin` (delegations admin; signed with by chainsync, and by whoever runs `chainctl` via `extra_signer_arns`), `me-funder` (chainsync's funding account), `me-deployer`. `ECC_SECG_P256K1`. |
| 2 symmetric KMS keys | `vault` (wraps the vault data key) and `charity-wrap` (wraps the charity seed). Automatic rotation on (symmetric only). |
| Aliases | `alias/<name_prefix>-<key>`; use the alias as the `GLASSBOX_<ROLE>_KMS_KEY` value. |
| Key policies | Account root delegates to IAM; key administrators manage but get no `Sign`/`Decrypt`; only administrators may schedule deletion, disable or re-policy; only the owning service roles may `Sign`; wrap keys refuse `Encrypt`/`ReEncrypt` and any `Decrypt`/`GenerateDataKey` without the right encryption context. |
| 3 + N secret shells | `internal-token`, `staff-token`, `database-url`, and `agent-<role>-token` per `agent_token_roles`. **No value is ever set by Terraform.** |
| One IAM policy per service | `log`, `api`, `gateway`, `anchor`, `chainsync` (and `inference`, `publisher`, `agents` for services outside this repository). `kms:Sign` + `kms:GetPublicKey` on that service's keys only; `kms:Decrypt` on the vault and charity-wrap keys for the API only, with the encryption-context condition; `secretsmanager:GetSecretValue` on that service's secrets only. |
| IRSA roles | One per service in `service_accounts`, only if `oidc_provider_arn` is set. Trust is pinned to `system:serviceaccount:<namespace>:<name>` and `aud = sts.amazonaws.com`. |
| `chainsync` policy | `kms:Sign` + `kms:GetPublicKey` on `chainsync`, `me-funder` and `me-admin`; `kms:GetPublicKey` only (no `Sign`) on `me-agent`, to derive the gateway's address; `secretsmanager:GetSecretValue` on `internal-token`. Nothing else. The `me-admin` key policy now allows the `chainsync` role to sign (it denied everyone before). |
| SMS (optional) | `sms_enabled = true` adds `sns:Publish` on `*` plus a deny on every topic ARN to the **gateway** policy (`SMS_PROVIDER=aws-sns`). Off by default, so the gateway policy is unchanged unless you opt in. |
| `wrap-once` policy | `kms:GenerateDataKey` (with the encryption-context condition) for the human who runs `keyctl wrap-*`, plus `GetPublicKey` on the keys. Attach via `operator_role_names`, wrap, detach. |

Safeguards: every key and secret has `lifecycle { prevent_destroy = true }`; `deletion_window_in_days = 30` (the AWS
maximum) on keys, 30 days recovery on secrets (`secret_recovery_window_days`).

## Use

```hcl
module "glassbox_aws" {
  source = "./infra/terraform/aws"          # the caller configures the AWS provider (region, credentials)

  environment            = "prod"
  name_prefix            = "glassbox"
  oidc_provider_arn      = "arn:aws:iam::<account>:oidc-provider/oidc.eks.<region>.amazonaws.com/id/<id>"
  key_administrator_arns = ["arn:aws:iam::<account>:role/<terraform-role>", "arn:aws:iam::<account>:role/<break-glass>"]
  # the human who runs chainctl needs to sign with the admin key:
  extra_signer_arns      = { "me-admin" = ["arn:aws:iam::<account>:role/<chain-admin>"] }
}
```

Run Terraform as a role listed in `key_administrator_arns` (the key policy denies everyone else the right to change it). All
principals named in a policy must exist when it is applied.

## After `apply`

1. Set each secret's value out of band, once (values never pass through Terraform or its state):
   `aws secretsmanager put-secret-value --secret-id <arn from output secret_arns> --secret-string '...'`.
2. Derive identities and wrap the two in-memory secrets (as an identity that holds the `wrap-once` policy). The exact
   commands are the outputs `keyctl_did_commands`, `keyctl_address_commands` and `keyctl_wrap_commands`. Run the wrap
   commands **once** per environment.
3. Put the output `service_env` values in the ConfigMap (`infra/k8s/config.yaml`; keys and ids are not secret), the
   ciphertexts in configuration, annotate each service account with the matching `service_role_arns` entry
   (`eks.amazonaws.com/role-arn`), then set `GLASSBOX_KEY_PROVIDER=aws-kms` and `GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager`.

## Not covered

- Rotation lambdas for secrets (rotate by `put-secret-value`; services pick the new value up without a restart).
- A customer-managed key for the secrets (they use `aws/secretsmanager`).
- CloudTrail, alarms and the multi-region key option described in `docs/kms.md`.
- Creation of the EKS cluster or its OIDC provider: `../hosting` creates them; pass its `oidc_provider_arn` output here.
