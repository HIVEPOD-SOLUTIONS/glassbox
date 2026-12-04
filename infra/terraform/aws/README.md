# AWS side of Glassbox: KMS keys, Secrets Manager shells, IAM

This module creates what [`docs/kms.md`](../../../docs/kms.md) tells you to create by hand.

> **Status: formatted and validated, not planned, not applied** (the Valkey resources too). `terraform fmt -check -recursive infra/terraform` and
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
| Key policies | Account root delegates to IAM; key administrators manage but get no `Sign`/`Decrypt`; only administrators may schedule deletion, disable or re-policy; only the owning service roles may `Sign`; wrap keys refuse `Encrypt`/`ReEncrypt`, `Decrypt` by any principal but the API role (so an IAM `kms:Decrypt` grant elsewhere, an account admin's for example, cannot unwrap them), and any `Decrypt`/`GenerateDataKey` without the right encryption context. |
| 5 + N secret shells | `internal-token`, `staff-token`, `database-url`, `donation-token` (read by the API: the one bearer that may record a gift, so the shared internal token cannot; **give it a value before putting `DONATION_TOKEN_SECRET_ID` in the ConfigMap**, because a secret with no value stops the API from starting, or leave the variable out to keep using the internal token), `payout-token` (the API and gateway only: the right to change payout state, which the API now requires outside development), and `agent-<role>-token` per `agent_token_roles`. **No value is ever set by Terraform.** |
| One IAM policy per service | `log`, `api`, `gateway`, `anchor`, `chainsync` (and `inference`, `publisher` and one per agent role, `agent-intake`, `agent-payout`, `agent-support`, `agent-payout-reader`, for services outside this repository; there is no shared `agents` role). `kms:Sign` + `kms:GetPublicKey` on that service's keys only; `kms:Decrypt` on the vault and charity-wrap keys for the API only, with the encryption-context condition; `secretsmanager:GetSecretValue` on that service's secrets only. Each agent role reads only its own `agent-<role>-token`; the shared `internal-token` goes only to roles in `agent_internal_token_roles` (default `intake`, whose receipt sink calls `/internal/*`; the payout agent never has it). |
| IRSA roles | One per service (or agent role) in `service_accounts`, only if `oidc_provider_arn` is set. Trust is pinned to `system:serviceaccount:<namespace>:<name>` and `aud = sts.amazonaws.com`. |
| `chainsync` policy | `kms:Sign` + `kms:GetPublicKey` on `chainsync`, `me-funder` and `me-admin`; `kms:GetPublicKey` only (no `Sign`) on `me-agent`, to derive the gateway's address; `secretsmanager:GetSecretValue` on `internal-token`. Nothing else. The `me-admin` key policy now allows the `chainsync` role to sign (it denied everyone before). |
| SMS (optional) | `sms_enabled = true` adds `sns:Publish` on `*` plus a deny on every topic ARN to the **gateway** policy (`SMS_PROVIDER=aws-sns`). Off by default, so the gateway policy is unchanged unless you opt in. |
| Valkey cache (optional) | `valkey_enabled = true` creates an ElastiCache for Valkey replication group (`valkey.tf`: TLS, encryption at rest, AUTH, 2 nodes with failover by default, no snapshots), a security group that admits only `valkey_client_security_group_ids` on 6379, a `valkey-url` secret shell (without `prevent_destroy`), and `secretsmanager:GetSecretValue` on it for the API and gateway. The AUTH token comes from a secret **you create first** (`valkey_auth_token_secret_id`), read as an ephemeral value and sent as a write-only argument, so it is never in the configuration or the state. This needs Terraform 1.11 or later. Off by default. See [docs/valkey.md](../../../docs/valkey.md). |
| NATS URL secret (optional) | `nats_enabled = true` creates a `nats-url` secret shell (without `prevent_destroy`) and lets the API, gateway and log read it, for the optional event notifications. AWS has no managed NATS, so no server is created: use Synadia Cloud or run NATS yourself. See [docs/nats.md](../../../docs/nats.md). |
| `wrap-once` policy | `kms:GenerateDataKey` (with the encryption-context condition) for the human who runs `keyctl wrap-*`, plus `GetPublicKey` on the keys. Attach via `operator_role_names`, wrap, detach. |

Safeguards: every key and secret (except the optional `valkey-url`) has `lifecycle { prevent_destroy = true }`; `deletion_window_in_days = 30` (the AWS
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

### Valkey, if `valkey_enabled`

1. Before the first apply, create the AUTH token secret (16 to 128 printable characters, none of `@ " /`):
   `aws secretsmanager create-secret --name glassbox/prod/valkey-auth-token --secret-string "$(openssl rand -hex 32)"`.
2. After `apply`, store the URL in the `valkey-url` secret shell (outputs `valkey_url_secret_arn` and
   `valkey_primary_endpoint`): `rediss://:<AUTH_TOKEN>@<endpoint>:6379`.
3. Set `VALKEY_ENABLED: "1"` in `infra/k8s/config.yaml` (`VALKEY_URL_SECRET_ID` is in `service_env`). To switch the
   cache off again without removing it, set it back to `"0"`, or create the file named by `VALKEY_OFF_FILE`.
4. To rotate the token: change the secret, raise `valkey_auth_token_version`, apply, then update the URL secret.

Setting `valkey_enabled` back to false removes the cache, its security group and the `valkey-url` secret (it is the
one secret shell without `prevent_destroy`, because its value is just the endpoint and the token you still hold).
It goes into the 30-day recovery window like any deleted secret. To stop using the cache without removing it, set
`VALKEY_ENABLED` to `"0"` instead.

## Not covered

- Rotation lambdas for secrets (rotate by `put-secret-value`; services pick the new value up without a restart).
- A customer-managed key for the secrets (they use `aws/secretsmanager`).
- CloudTrail, alarms and the multi-region key option described in `docs/kms.md`.
- Creation of the EKS cluster or its OIDC provider: `../hosting` creates them; pass its `oidc_provider_arn` output here.
