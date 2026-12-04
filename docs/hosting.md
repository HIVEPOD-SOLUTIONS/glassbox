# Hosting Glassbox in production

Operator checklist of what to supply and in which order: [`deploy-checklist.md`](deploy-checklist.md).

One page for the whole picture: what runs, where, in what order to stand it up, what it costs (roughly), how to back it up and
restore it, and what is not covered.

> **Status.** Everything here is written and statically checked; **none of it has been applied to a real AWS account or run on a
> real cluster.** Terraform was `fmt`-checked and `validate`d, never planned or applied. The Kubernetes manifests render with
> `kubectl kustomize` and parse as YAML, but were not schema-validated against a cluster API and never applied. The SMS provider
> is tested against a fake SNS client only; nothing has ever been sent. Treat every command below as untested until you have run it
> in a scratch account.

## 1. Components

| Component | What it is | Runs on | State | Keys / AWS permissions |
|---|---|---|---|---|
| `web` | Next.js app (staff and public pages) | EKS, 2 replicas | none | none |
| `api` | case API, rules engine, passkeys | EKS, 2 replicas | PostgreSQL (RDS) | KMS Sign on `api`, `rules`; Decrypt on `vault`, `charity-wrap`; its secrets |
| `gateway` | the only path from agents to side effects; payouts, SMS | EKS, 1 replica | in memory (revocation cache, SMS dedupe) | KMS Sign on `gateway`, `payout`, `me-agent`; its secrets; optional `sns:Publish` |
| `log` | transparency log (append-only Merkle log) | EKS, 1 replica | **`entries.jsonl` on a volume** (`log-data`) | KMS Sign on `log`; its secrets |
| `anchor` | writes log checkpoints to the chain | EKS, 1 replica | small state file on a volume (`anchor-data`) | KMS Sign on `anchor`, `me-operator`; its secrets |
| `chainsync` | registers and revokes delegations on-chain, tops up fee accounts, copies contract admin events into the log | EKS, **exactly 1 replica**, Recreate | funding-budget ledger on a volume (`chainsync-data`) | KMS Sign on `chainsync`, `me-funder`, `me-admin`; GetPublicKey only on `me-agent`; its secrets |
| PostgreSQL | managed RDS, private subnets, Multi-AZ | RDS | all case state, encrypted recipient vault | KMS data key |
| Agents (Python) | intake, support, payout | outside this repository's manifests | none | call the gateway with Biscuit tokens |
| Contracts | delegations, treasury, anchor (CosmWasm) | ME Network testnet, deployed by hand | on chain | admin / deployer keys, never deployed to the cluster |

AWS side: VPC, RDS, EKS, ECR, a data KMS key (`infra/terraform/hosting`); signing and wrapping KMS keys, Secrets Manager secret
shells, per-service IAM policies and IRSA roles (`infra/terraform/aws`). Details of the key model are in [`kms.md`](kms.md).

Network paths (enforced by `infra/k8s/networkpolicy.yaml` once the CNI enforces them): browser to Ingress to `web`, `api`, `log`;
`web` to `api`, `log`, `anchor`, `gateway` (health check); `api` to `log` and Postgres; `gateway` to `api` and `log`;
`anchor` and `chainsync` to `log`; everything to DNS; `api`, `gateway`, `log`, `anchor`, `chainsync` to HTTPS outside the VPC (AWS
APIs and the chain REST node).

## 2. Order to stand it up

Do each step to completion before the next; each one has a place to stop and check.

1. **Hosting Terraform** (`infra/terraform/hosting`, see its README). Set `environment`, a current `cluster_version`, and
   `cluster_public_access_cidrs` (or reach the API over a VPN). Review `terraform plan` yourself; this module has never been planned.
   Outputs you need next: `oidc_provider_arn`, `cluster_name`, `db_master_secret_arn`, `ecr_repository_urls`.
2. **AWS KMS module** (`infra/terraform/aws`). Pass `oidc_provider_arn` from step 1 and `key_administrator_arns`. Add
   `extra_signer_arns = { "me-admin" = [<the person who runs chainctl>] }` if a human also signs admin transactions. Set
   `sms_enabled = true` only if you will use real SMS. Apply as a role listed in `key_administrator_arns`.
3. **Keys, with `keyctl`.** Run the output commands: `keyctl_did_commands` (the `did:key` of every Ed25519 key, including
   `chainsync`), `keyctl_address_commands` (the account address of `me-operator`, `me-agent`, `me-admin`, `me-funder`,
   `me-deployer`), and **once** `keyctl_wrap_commands` (vault key and charity seed). Fund nothing yet; record the addresses.
4. **Secrets.** `put-secret-value` for `internal-token`, `staff-token`, `database-url`, agent tokens (values never pass
   through Terraform). For the database: connect with the RDS master secret (`db_master_secret_arn`) from inside the VPC, create a
   **non-superuser** application role so row-level security applies, and store that role's URL in `database-url`.
5. **Images.** Build each service (`docker build -f services/<name>/Dockerfile .` from the repository root; `web/Dockerfile` needs the
   `NEXT_PUBLIC_*` build args) and push to the ECR repository with an **immutable tag** (a git sha or release; a tag cannot be
   overwritten, `latest` can be pushed once only). Edit the image names in `infra/k8s` to the ECR URLs and tags (a kustomize `images:`
   block). Scan results are in ECR; decide what severity blocks a release.
6. **Kubernetes** (`infra/k8s`). `aws eks update-kubeconfig`, create the namespace, install an Ingress controller (the manifest
   assumes ingress-nginx in namespace `ingress-nginx`) and cert handling, fill `config.yaml` from the `service_env` output, the
   `did:key` values (`LOG_ALLOWED_SIGNERS` as `did=type|type` bindings from the `log_allowed_signer_types` output, `LOG_SIGNER_DID`), the wrapped ciphertexts, annotate each service account with its
   `service_role_arns` entry (the ServiceAccounts are declared in `serviceaccounts.yaml` and, for chainsync, `chainsync.yaml`, and each
   Deployment already names its `serviceAccountName`; replace `<ACCOUNT_ID>`; then run `scripts/check-deploy-config.py`, see
   [`deploy-checklist.md`](deploy-checklist.md)). Create `glassbox-secrets` from `secrets.example.yaml`'s
   instructions. Set the Postgres CIDR in `networkpolicy.yaml` to your `vpc_cidr`. `kubectl apply -k infra/k8s`. Leave
   `chainsync.yaml`'s `REPLACE_` values until step 8: it will crash-loop, by design, until they are real. Confirm the
   NetworkPolicies are actually enforced (see section 7) before trusting them.
7. **Deploy the contracts** to the ME testnet from an administrator's machine with the procedure in
   [`me-testnet.md`](me-testnet.md) (`chainctl`; the admin and deployer keys are used from there, never from the cluster). Record
   the three contract addresses and the chain parameters.
8. **Enable chainsync in dry-run.** Fill every `REPLACE_` value in `chainsync-config` (chain, contract addresses, `FUND_*`
   limits, `CHAINSYNC_MAX_PER_*`, `FUND_ADDRESSES`) and the role ARN in its ServiceAccount; keep `CHAINSYNC_DRY_RUN: "1"`. Apply.
   Watch `kubectl logs deploy/chainsync` and `GET /status` (port-forward the Service): it computes and logs what it would send and
   sends nothing. Check the alerts, the addresses it would fund, and the budget figures against what you intend.
9. **Go live, deliberately.** Fund the `me-funder` account with no more than the budget you are prepared to lose; set
   `CHAINSYNC_DRY_RUN: "0"`; restart (Recreate). The pause switch is the file named by `CHAINSYNC_PAUSED_FILE` on the volume (the
   image has no shell: use `kubectl debug` with an ephemeral container mounting the volume, or a one-off pod on the PVC). To stop
   immediately: set `CHAINSYNC_DRY_RUN: "1"` and roll, or scale to 0. Then switch the gateway and anchor to the chain
   (`PAYOUT_RAIL=me`, `ANCHOR_CHAIN=me`) in their own step.

## 3. Cost and sizing (honest uncertainty)

These are order-of-magnitude figures for a small pilot, using list prices I remember, **not measured and not quoted from
the AWS price list**; prices differ by region and change. Treat them as "which lines dominate", then check the AWS pricing
calculator for your region.

| Line | Default | Rough monthly (USD) | Notes |
|---|---|---|---|
| EKS control plane | 1 cluster | about 73 | fixed; standard-support Kubernetes versions only, extended support costs more |
| Nodes | 2 x t3.large on demand | about 120-150 | the services request little; the headroom is for kube-system, probes and rollouts |
| RDS PostgreSQL | db.t4g.medium Multi-AZ, 50 GiB gp3 | about 120-160 (about 60-80 single-AZ) | storage autoscaling, backups beyond the DB size, Performance Insights (7 days free) and enhanced monitoring add a little |
| NAT gateway | `single` | about 35 plus data processing | `one_per_az` doubles or triples the hourly part; the S3 endpoint keeps image layers off it |
| EBS volumes | nodes 2 x 50 GiB, PVCs 5 + 0.1 + 1 GiB | about 10-15 | |
| CloudWatch (EKS control plane, flow logs, RDS exports) | 90-day retention | very uncertain, tens to a few hundred | flow logs on `ALL` traffic are the usual surprise; use `REJECT` or shorter retention to cut it |
| KMS | about 15 keys | about 15 plus requests | $1 per key-month; every `Sign` is a billed request. Per-record signing of a busy log is the cost to watch |
| Secrets Manager | about 8 secrets | about 3-5 | plus the RDS-managed master secret |
| ECR | 6 repositories | a few | storage only, lifecycle policy limits it |
| SMS (if enabled) | per message | **depends on country, can dominate** | SNS prices vary widely by destination; set the account's monthly SMS spend limit |

Order of magnitude for the base platform: roughly **US$400-600 a month** with Multi-AZ and one NAT, before data transfer and SMS.
The cheap way to run staging: `db_multi_az = false`, one node, `cluster_public_access_cidrs` set, short log retention.

Sizing guesses I cannot defend with measurements: the `t3.large` nodes, `db.t4g.medium`, 50 GiB, the pod requests (50m CPU,
64 Mi) and limits (512 Mi; chainsync 256 Mi). Load-test before launch. The log keeps every entry in memory (it replays
`entries.jsonl` at start and refuses a tampered file), so its memory grows with log size: watch it and raise its limit before
it matters, and expect start time to grow with the file.

## 4. Backups and restore

### PostgreSQL

- RDS automated backups (default 14 days, point-in-time recovery) and deletion protection are on; a final snapshot is taken on
  deletion and automated backups are kept after the instance is deleted (`delete_automated_backups = false`). Backups are encrypted
  with the data KMS key: **losing or scheduling deletion of that key makes every backup unreadable.**
- The recipient vault (phone, name, salt) is encrypted at the application layer under the vault data key, which exists only as
  ciphertext under the `vault` KMS key. A database restore is useless without the `vault` and `charity-wrap` keys and the two
  ciphertexts (`GLASSBOX_VAULT_KEY_CIPHERTEXT`, `GLASSBOX_CHARITY_SEED_CIPHERTEXT`): keep those ciphertexts somewhere outside the
  cluster too (they are not secret).
- Restore: `aws rds restore-db-instance-to-point-in-time` (or from a snapshot) creates a **new** instance; it does not overwrite.
  Give it the same subnet group, security group, parameter group and KMS key, repoint `database-url`, restart the API. Then verify:
  the API starts (it refuses to start without the vault key), a known case reads back, and the case timeline matches the log (the
  records the log holds for that case, from the public explorer, must match what the database claims happened). Rehearse this in
  staging; an untested backup is a hope.
- Not done by this repository: copies to another region or account, `pg_dump` exports, restore drills.

### The log's data directory

The log service stores one append-only file, `entries.jsonl` (one signed entry per line), plus the allowed-signers file it may
write beside it, on the `log-data` PersistentVolume (EBS, 5 GiB by default, **ReadWriteOnce, one zone, one copy**). This is the
only copy of the public record. Losing it loses the log; truncating it silently shortens history. Back up:

- `entries.jsonl` (and the signers file in the same directory): EBS snapshots of the volume on a schedule (AWS Backup or Data
  Lifecycle Manager; neither is configured here), plus a periodic copy to another account or region. Because the file is
  append-only, a copy taken at any instant is a valid prefix as long as the last line is complete; the log refuses to start on a
  partial or corrupt line, so cut a torn tail before restoring it.
- The anchor's state file in `anchor-data`, and chainsync's ledger in `chainsync-data` (the funding budget spent so far; lose it and
  a restart could spend the day's budget again). Both are small.
- The keys are in KMS (not on the volume). Do not copy the log key anywhere.

**Verify a restore against the signed checkpoints.** The log's integrity does not rest on trusting the disk:

1. Start the log on the restored file. It recomputes every leaf hash and checks the indexes are in order, and refuses to start on
   any mismatch ("leaf hash mismatch ... refusing to start on a tampered log").
2. Fetch the checkpoint it now serves (`GET /checkpoint`) and compare **size and root** with an independent, earlier
   checkpoint: the latest `checkpoint.anchor` record (its `log_size` and `root_hash`, written to the chain by the anchor service), a
   mirror, or any verifier's saved checkpoint (the web verifier and `docs/verify-checklist.md`).
3. The restored size must be **at least** the latest anchored size, and a consistency proof (`GET /v1/proof/consistency`) from the anchored checkpoint to the
   current one must verify (RFC 9162). A restore that is smaller than an anchored checkpoint has lost entries, and that is
   visible to everyone holding that checkpoint. Do not paper over it: publish the gap.
4. Entries appended after the last backup but before the failure are lost to the log but may exist as chain transactions or in the
   API's database; reconcile them (chainsync's copy of contract admin events makes the chain side visible) rather than re-signing
   history.

## 5. What is not covered

- Anything verified on real AWS or a real cluster (section top). In particular: Terraform plan output, quotas, the key-policy `Deny`
  behaviour, IRSA role assumption, the EBS CSI driver and PVC binding, NetworkPolicy enforcement, the read-only root filesystem of
  the `web` image, whether `kubectl apply` accepts every field.
- Ingress controller, certificates, DNS, WAF, rate limiting at the edge, CDN for the log's read endpoints.
- Observability: Prometheus, alert routing, dashboards (chainsync exposes `/metrics` and `/status`; nothing scrapes them),
  log shipping beyond CloudWatch for the control plane and RDS, CloudTrail, GuardDuty, AWS Config.
- Backups beyond what is listed (no cross-region copies, no AWS Backup plan, no `pg_dump`), and disaster recovery of the whole account.
- mTLS between services, a service mesh, pod-level egress filtering beyond the NetworkPolicies, image signing and admission control.
- Horizontal scaling of `gateway` (its SMS dedupe and revocation cache are per process), of `log` and `anchor` (single-writer
  volumes) and of `chainsync` (exactly one, always).
- SMS beyond the AWS SNS provider: sender-ID registration and country rules, origination numbers, opt-out handling, delivery
  receipts, a per-destination rate limit (only a country-prefix allowlist and a per-message segment cap exist).
  Who can be texted is scoped, though: `sms.send` takes a case id plus that case's access token (never a number), the API
  checks the pair, and a wrong pair looks like an unknown case, so an agent can text only cases it holds the token for.
- The agents' own hosting, model inference hosting, and the ME contracts' upgrade and migration procedure.
- Remote Terraform state (backend, encryption, locking) and the CI pipeline that would run `plan` for review.

## 6. Operating notes

- `prevent_destroy` guards the database, the KMS keys and the secret shells. They must be removed on purpose, in a reviewed change,
  to retire an environment.
- Node drains: `api` and `web` have PodDisruptionBudgets (2 replicas, `minAvailable: 1`). `log`, `anchor`, `gateway` and
  `chainsync` are single replicas and restart briefly on a drain; `chainsync` and the volume-backed ones use `Recreate`, so a
  rollout stops the old pod first.
- The `api` rate limiter for the passkey ceremonies is in memory per replica, so with two replicas the effective limit is up to double.

## 7. Checking NetworkPolicy enforcement

After step 6, prove it rather than assume it. From a throwaway pod in the namespace with no `app` label, `curl http://log:8081/healthz`
must **fail** (default deny) while the same from a pod labelled `app: web` must succeed. If both succeed, the CNI is not enforcing
policy: confirm the vpc-cni add-on has `enableNetworkPolicy` set and the node group runs a CNI version that supports it.
