# Go-live checklist

What an operator must supply, in order, to run Glassbox for real. It is a summary: the detail is in
[`hosting.md`](hosting.md) (order of stand-up), [`kms.md`](kms.md) (keys, secrets, IAM), [`passkeys.md`](passkeys.md),
[`payout-rails.md`](payout-rails.md), [`nats.md`](nats.md) and [`valkey.md`](valkey.md).

> **What has been checked.** `terraform fmt` and `terraform validate` pass on `infra/terraform/aws`; `kubectl kustomize infra/k8s`
> renders; `scripts/check-deploy-config.py` has unit tests (`python3 -m unittest scripts/test_check_deploy_config.py`).
> **Nothing here has ever been planned, applied or run against a real AWS account or cluster**, and the checker only reads
> a render: it cannot see your AWS account, your secret values (beyond the env files you hand it) or whether the services start.
> It is advisory; the services' own startup checks remain the authority.

## 1. Order

1. `terraform apply` in `infra/terraform/hosting`, then `infra/terraform/aws` (pass `oidc_provider_arn`, `key_administrator_arns`;
   set `payout_providers`, `valkey_enabled`, `nats_enabled`, `dashboard_treasury_controls`, `sms_enabled` as you need them;
   list the agent service accounts in `service_accounts` if you run the agents under IRSA).
2. Run the `keyctl_*` output commands (DIDs, addresses, and **once** the two wrap commands). Record the output.
3. Put the secret values (section 2). Terraform only creates empty shells.
4. Fill `infra/k8s/config.yaml` from the `service_env` output and the hosts below; fill `chainsync-config` if chainsync runs.
5. Annotate the ServiceAccounts: in `infra/k8s/serviceaccounts.yaml` (and `chainsync.yaml`) replace `<ACCOUNT_ID>` with the
   account id, using `terraform output service_role_arns`. Names must match the Terraform `service_accounts` (`glassbox-<service>`)
   and the role name is `<name_prefix>-<service>`.
6. Create `glassbox-secrets` (only what has no Secrets Manager home) and, with events on, the NATS secrets (section 4).
7. Run the checker on the render, with any plaintext env file you used for the Secret:

   ```
   kubectl kustomize infra/k8s | scripts/check-deploy-config.py - [prod.env ...]
   ```

   Fix every FAIL. Read each WARN and decide. The checker prints no secret values. Against the unedited repository template it
   reports FAIL on purpose (placeholders, missing secrets).
8. Only then `kubectl apply -k infra/k8s` (see `hosting.md` section 2 for the rest: images, NetworkPolicy check, contracts,
   chainsync dry run).

## 2. Secrets (Secrets Manager, set with `aws secretsmanager put-secret-value`)

| Terraform secret | Variable in `config.yaml` | Read by | Notes |
|---|---|---|---|
| `internal-token` | `INTERNAL_TOKEN_SECRET_ID` | log, api, gateway, anchor, chainsync, intake agent | the shared bearer for `/internal/*`. Never the payout agent. |
| `staff-token` | `STAFF_TOKEN_SECRET_ID` | api | required by the code path even with passkeys; give it a long random value |
| `database-url` | `DATABASE_URL_SECRET_ID` | api | URL of a **non-superuser** Postgres role (row-level security) |
| `payout-token` | `PAYOUT_TOKEN_SECRET_ID` | api, gateway | **must differ from the internal token**; the API refuses to start outside development without it |
| `donation-token` | `DONATION_TOKEN_SECRET_ID` | api | optional (without it the internal token can record a gift). **If you put the variable in the ConfigMap the secret must have a value, or the API will not start.** |
| `agent-<role>-token` | `GLASSBOX_<ROLE>_TOKEN_SECRET_ID` (agent's own env, not `config.yaml`) | that agent only | Biscuit token per agent role; each agent role has its own IAM role (`terraform output agent_env`) |
| `valkey-url` | `VALKEY_URL_SECRET_ID` | api, gateway | only with `valkey_enabled`; set `VALKEY_ENABLED: "1"` yourself after it has a value |
| `nats-url` | `NATS_URL_SECRET_ID` | api, gateway, log | only with `nats_enabled` |
| provider secrets (`payout_providers`) | `<NAME>_SECRET_ID` | gateway | see section 5 |

With `GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager` a plaintext `INTERNAL_TOKEN`, `STAFF_TOKEN`, `DATABASE_URL`, `PAYOUT_TOKEN` or
provider credential is **refused**, and without it a `*_SECRET_ID` is refused: do not mix.

## 3. Hosts, accounts, people

- **Hosts.** Replace every `example.org` in `config.yaml` (`CORS_ORIGIN`, `WEBAUTHN_*`) and in the Ingress in `glassbox.yaml`.
  `WEBAUTHN_RP_ID` is the registrable host; `WEBAUTHN_ORIGINS` are full `https://` origins without a trailing slash. A wrong value
  silently breaks sign-in. Set `STAFF_AUTH: passkey`.
- **AWS.** Account id (ServiceAccount role ARNs), `AWS_REGION`, the KMS aliases and the two wrap ciphertexts, `LOG_ALLOWED_SIGNERS`,
  `LOG_SIGNER_DID`, `CHARITY_DID` (from `keyctl did` / `wrap-charity-seed`). No `GLASSBOX_DEV_KEYS`, no `GLASSBOX_*_KEY` seeds.
- **Two staff, minimum.** Rules are drafted and published by different people: a staff role of `program_lead` or `admin` for both, each
  signing `rule.publish` with their own passkey (no setup beyond enrolment) or with an Ed25519 `signing_did` (`go run ./cmd/staff-key`;
  the seed is pasted in the browser; it is not a KMS key). Treasury
  controls and stuck-payout resolution need two `admin`s. Enrol each person's passkey with an admin-created enrollment link
  (`passkeys.md`); keep a second admin passkey so the last one is never removed. The `staff` table has no API to insert rows: seed it
  by `cmd/seed` or operator SQL.
- **Chain.** For `PAYOUT_RAIL=me` / `ANCHOR_CHAIN=me`: `ME_REST_URL`, `ME_CHAIN_ID`, `ME_BECH32_PREFIX`, `ME_FEE_DENOM`,
  `ME_FEE_AMOUNT`, `ME_GAS_LIMIT`, the contract addresses; keys in KMS (`ME_*_KMS_KEY`). Hex keys are refused when `ME_CHAIN_ID` is `me-chain`.

## 4. Optional: events and cache

- **NATS** (`NATS_ENABLED: "1"`): `NATS_URL` or `NATS_URL_SECRET_ID`; with the in-cluster `nats.yaml` (not in the kustomization, apply by hand)
  create the `glassbox-nats` (`NATS_PASSWORD`) and `glassbox-nats-tls` (`tls.crt`, `tls.key`, `ca.crt`) Secrets first, and put the URL
  `tls://glassbox:<password>@nats.glassbox.svc:4222` in the `nats-url` secret or `glassbox-secrets`.
- **Valkey** (`VALKEY_ENABLED: "1"`): the `valkey-url` secret (`rediss://:<auth>@<primary endpoint>:6379`) and the AUTH token secret
  named by `valkey_auth_token_secret_id`.

## 5. Payments

Set `PAYOUT_RAIL` (it is `simulated` in the template: no money moves). For a mobile-money rail also set `PAYOUT_ROUTES`,
`PAYOUT_FX_RATES` + `PAYOUT_FX_AS_OF` (non-USD routes), `PAYOUT_LIMITS`, and preferably `PAYOUT_DAILY_CAP_USD` / `PAYOUT_PAUSED_FILE`.
Each provider has a `*_ENV` of `sandbox` or `production` with no default.

| Rail | Settings and credentials |
|---|---|
| `mpesa` | `MPESA_ENV`, `MPESA_SHORTCODE`, `MPESA_INITIATOR_NAME`, `MPESA_CALLBACK_BASE_URL` (public https of the gateway); credentials `MPESA_CONSUMER_KEY`, `MPESA_CONSUMER_SECRET`, `MPESA_INITIATOR_PASSWORD`, `MPESA_CALLBACK_SECRET` (24+ chars), `MPESA_CERT_PEM`; production also `MPESA_CALLBACK_IPS` |
| `mtn-momo` | `MTN_ENV`, `MTN_TARGET_ENV`; `MTN_SUBSCRIPTION_KEY`, `MTN_API_USER`, `MTN_API_KEY` |
| `flutterwave` | `FLW_ENV`; `FLW_SECRET_KEY`, `FLW_WEBHOOK_HASH` |
| `paystack` | `PAYSTACK_ENV`; `PAYSTACK_SECRET_KEY` |
| `me` | the chain settings in section 3 |

Provider webhooks must reach the gateway: route only `/webhooks/*` of the gateway through the Ingress (not provided by the template).
Only M-Pesa has ever been run against a provider (the Daraja sandbox, once, `payout-rails.md`).

## 6. Known gaps

The checker does not validate the content of `PAYOUT_ROUTES`/`PAYOUT_LIMITS`, the reachability of any URL, or secret values in AWS.
Agents run outside these manifests; each has its own role and token, and only the intake agent has the internal token (`kms.md`).
