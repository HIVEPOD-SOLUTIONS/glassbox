# infra

- `k8s/`: kustomize manifests for the log, API, gateway, anchor and web (`kubectl kustomize infra/k8s`).
  Renders cleanly but has not been applied to a real cluster. Postgres is external. Secrets are a template
  (`secrets.example.yaml`): the key list is in the file. The images (`ghcr.io/glassbox/*`) are placeholders until a
  registry is chosen. The web image needs `NEXT_PUBLIC_API_URL` / `NEXT_PUBLIC_LOG_URL` / `NEXT_PUBLIC_ANCHOR_URL` at build time; the anchor service must be reachable from visitors' browsers.
- `terraform/hosting/`: the platform the manifests run on: VPC (public and private subnets, NAT choice), PostgreSQL RDS (private,
  encrypted, Multi-AZ by default, backups, generated master password in Secrets Manager), EKS with a managed node group, the OIDC
  provider that `terraform/aws` takes as `oidc_provider_arn`, and one ECR repository per service. Formatted and validated, not
  planned or applied. See its README and [`docs/hosting.md`](../docs/hosting.md) (order of stand-up, cost, backups, what is not covered).
- `k8s/chainsync.yaml`, `k8s/networkpolicy.yaml`, `k8s/pdb.yaml`: the chainsync workload (one replica, Recreate, PVC, dry-run by
  default), default-deny NetworkPolicies with the service paths allowed, and PodDisruptionBudgets for api and web.
- `terraform/aws/`: the AWS side of production, formatted and `terraform validate`d (provider 6.74.0), but not planned or
  applied against any AWS account: KMS keys (Ed25519, secp256k1, symmetric), aliases, key policies, Secrets Manager secret shells (no values),
  one least-privilege IAM policy per service and IRSA roles. See its README. Hackathon hosting still needs only one small VM
  running `docker compose`.

**Keys (production): AWS KMS.** Set `GLASSBOX_KEY_PROVIDER=aws-kms` and no signing key is an environment variable or a file.
Keys live in KMS and are used through `kms:Sign`; each service runs under its own IAM role (IRSA ServiceAccount, commented
examples in `k8s/glassbox.yaml`) allowed to use only its own keys. The variables are commented in `k8s/config.yaml`; the
Secret then holds only `DATABASE_URL`, `INTERNAL_TOKEN` and `STAFF_TOKEN`. Everything is in [`docs/kms.md`](../docs/kms.md).
Not yet run against real AWS.

**Shared secrets (production): AWS Secrets Manager.** `GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager` moves those three out
of the Secret too: set `INTERNAL_TOKEN_SECRET_ID`, `STAFF_TOKEN_SECRET_ID` and `DATABASE_URL_SECRET_ID` in the ConfigMap
(commented in `k8s/config.yaml`) and delete the plaintext variables, which are refused. A rotated token is picked up
without a restart. Optional ME ID check before chain payouts: `ME_ID_REQUIRED=1`, `ME_REST_URL`, `ME_ID_MIN_KYC`.

Chain settings (`PAYOUT_RAIL=me`, `ANCHOR_CHAIN=me`): `ME_REST_URL`, `ME_CHAIN_ID`, `ME_BECH32_PREFIX`, `ME_FEE_DENOM`,
`ME_FEE_AMOUNT`, `ME_GAS_LIMIT` go in the ConfigMap; contract addresses too. `ME_OPERATOR_KEY_HEX` (anchor) and
`ME_AGENT_KEY_HEX` (gateway) are private keys: in production use `ME_OPERATOR_KMS_KEY` / `ME_AGENT_KMS_KEY` (KMS key ids, which
go in the ConfigMap) and leave the hex variables unset; they are refused if both are set. The delegation admin key
(`ME_ADMIN_KMS_KEY`, or `ME_ADMIN_KEY_HEX` in development) is never deployed: `chainctl` runs on the charity admin's own machine (its sending commands print a plan and need `--yes` and `ME_EXPECT_CHAIN_ID`;
see `docs/me-testnet.md`).

Gaps before real money: run the API as a non-superuser Postgres role (so row-level security applies), replace the
shared staff token with passkeys, keep the AWS KMS integration (above) as the only key source, serve the log's tiles from object storage/CDN, and add
mTLS between services.
