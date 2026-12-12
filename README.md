# Glassbox

An open trust layer that gives every AI model, agent action and payment a signed receipt on a
public, append-only log anyone can verify. First application: aid disbursement. Charities
publish eligibility rules as code, AI agents handle intake and payouts within signed limits,
and donors can trace every dollar.

> Status: the Go services, web app, Python agents, red-team suite and provenance CLI are built and tested
> locally. The contracts (anchor, delegations, treasury with admin controls, and an admin multisig) are written for
> CosmWasm and run, deployed through our own tooling, on an in-process chain built from the ME Hub's exact software
> (wasmd v0.43.0, wasmvm v1.4.1): [ADR 0002](docs/adr/0002-cosmwasm-contracts.md), [docs/me-testnet.md](docs/me-testnet.md).
> **Nothing has been sent to a public chain, AWS, SNS, a mobile-money provider or a Kubernetes cluster**: the live ME
> testnet, real AWS (KMS, Secrets Manager, Terraform apply), real SMS, the four mobile-money rails (M-Pesa, MTN MoMo,
> Flutterwave, Paystack: [docs/payout-rails.md](docs/payout-rails.md)), real Nitro attestation
> ([docs/attestation.md](docs/attestation.md)) and a real cluster are all untested; each is built and tested against fakes
> or synthetic data only. Local runs simulate the payout rail and the anchor chain. The full spec is in [docs/reference/Glassbox_Build_Specification.pdf](docs/reference/Glassbox_Build_Specification.pdf).

## Design principles

- **The rule decides, not the AI.** Models extract facts, the applicant confirms them, a signed CEL rule decides.
- **Agents only do what a signed permission allows.** Every tool call goes through the gateway.
- **Everything important is logged and signed.**
- **No personal data in public.** The log holds hash commitments only.
- **Pluggable connectors.** ME Network is the first anchor and payout connector.

## Layout

| Path | Language | What |
|---|---|---|
| `lib/` | Go | Shared: RFC 8785 JCS, did:key signing, log records, RFC 6962 Merkle proofs, Biscuit delegations |
| `services/log` | Go | Transparency log (RFC 6962 tree, file store, tiles), signed checkpoints, proofs |
| `services/api` | Go | Cases, rules, donations, appeals, tracking |
| `services/gateway` | Go | MCP proxy, policy checks, sandbox runner |
| `services/anchor` | Go | Anchors checkpoints to ME Network |
| `services/chainsync` | Go | Registers money delegations on chain from the public log, keeps fee accounts funded within a budget, mirrors chain admin events into the log (dry run by default; see docs/kms.md) |
| `crates/delegation` | Rust | Biscuit issue / verify / attenuate, revocation |
| `crates/verifier` | Rust to WASM | Whole-log, signature and Merkle-proof checks in the browser |
| `crates/delegation-wasm` | Rust to WASM | Reads and tests delegation tokens in the browser |
| `crates/attest`, `lib/attest` | Rust to WASM, Go | Verify AWS Nitro Enclave attestation documents (COSE, X.509 chain to the pinned AWS root, PCR policy) in the browser and on the server, against shared cross-language vectors |
| `enclave/` | Python | Reference Nitro Enclave application and vsock proxy for attested inference (cannot be run without a Nitro instance) |
| `contracts/` | CosmWasm (Rust) | anchor, delegations, treasury, multisig (`contracts/build.sh` builds the four with Rust 1.81.0; run on an in-process Hub-version chain; not deployed publicly) |
| `agents/` | Python | intake, payout, support (verification and reporting are grant-phase, not built) |
| `redteam/` | Python | Attack corpus (YAML) and harness |
| `provenance/` | Python | Model manifests, inference receipts, signing CLI, shared record formats |
| `web/` | TypeScript / Next.js | Donor, recipient, charity, explorer |
| `specs/` | JSON Schema | Log records, approvals, receipts, manifests, rules |
| `infra/` | Terraform, k8s | AWS keys, IAM and secrets; VPC, Postgres and EKS (both validated, never applied); hardened manifests (see docs/hosting.md) |

## Backend notes

- **Deviations from the spec**: Biscuit tokens are issued and checked in Go (`lib/delegation`) instead of the Rust
  crate, and amounts in tokens are integer cents (`amount_cents`). The log is a local append-only file, not
  Tessera on S3. The tool runner is in-process (timeout and secret scoping only); gVisor isolation, Cedar
  policy is not implemented. Valkey (a cache, [docs/valkey.md](docs/valkey.md)) and NATS JetStream (event notifications, [docs/nats.md](docs/nats.md)) are optional and off by default. Staff sign in with a passkey (`STAFF_AUTH=passkey|both`, see [docs/passkeys.md](docs/passkeys.md)) or, by default, a shared token plus `X-Staff-Id`.
- **ME Network is built but unverified**: `MEAnchorer` (`ANCHOR_CHAIN=me`) and `MEConnector` (`PAYOUT_RAIL=me`) sign and
  submit CosmWasm transactions through `lib/chain`, and `lib/chain/cmd/chainctl` registers and revokes delegations on chain (every sending command prints a plan and needs `--yes` and `ME_EXPECT_CHAIN_ID`).
  They have only run against an in-process fake node and `cw-multi-test`, never a real chain; the items in
  [docs/verify-checklist.md](docs/verify-checklist.md) are still open. Local runs use a simulated payout rail and a mock anchor chain.
  Chain payouts need a recipient `payout_address`; the web apply form asks for one when `CHAIN_PAYOUTS=1`. Delegations are registered on chain, the fee accounts funded and admin events mirrored by `services/chainsync`; Messages to an applicant go through the gateway, which looks up the case's own phone number and/or email address (whichever the applicant switched on, in their contact settings) so an agent can never choose one (`SMS_PROVIDER=aws-sns`, `EMAIL_PROVIDER=aws-ses` for real sends; see [`docs/notifications.md`](docs/notifications.md)).
- **Dev keys**: `GLASSBOX_DEV_KEYS=1` derives insecure keys for every role. Never use it outside local development.
  Production keys go in AWS KMS (`GLASSBOX_KEY_PROVIDER=aws-kms`, see [docs/kms.md](docs/kms.md); tested against a fake, not yet run on real AWS).
  Shared secrets (`INTERNAL_TOKEN`, `STAFF_TOKEN`, `DATABASE_URL`) can come from AWS Secrets Manager with `GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager`
  (rotation without restart), the Python signers and agents follow the same rules (`pip install -e "./provenance[aws]"`), and `infra/terraform/aws` creates
  the AWS side (validated, never applied). An optional API-side ME ID check (`ME_ID_REQUIRED=1`) refuses chain payouts to addresses without an active ME ID.
- **Agents**: the intake agent uses an OpenAI-compatible model when `MODEL_NAME`/`MODEL_BASE_URL`/`MODEL_DIGEST` are set,
  otherwise a deterministic rule-based extractor that says so in every receipt. Receipts are `unattested`. No model server is bundled.
- **Without Docker**: `DATABASE_URL=postgres://… scripts/with-stack.sh <command>` builds and runs the four services on dev keys,
  seeds, runs your command and tears down (used by CI for the demo and red-team suite).
- **Tests**: `make test` (Go, Rust, Python, web unit tests). Set `TEST_DATABASE_URL` to a throwaway Postgres to include the API
  integration tests. `make test-contracts` runs the CosmWasm contract tests. `make test-e2e` runs Playwright in the Chrome you
  already have against a real stack on ports 9080 to 9083 (`DATABASE_URL` must point at an empty database; see `scripts/e2e.sh`).
- **WASM bindings** are committed (`web/src/verifier-wasm`, `web/src/delegation-wasm`) and reproducible. `make wasm` rebuilds them and
  needs the rustc in `crates/WASM_TOOLCHAIN` and the wasm-bindgen-cli version in `Cargo.lock`; CI fails if the committed files differ.

## Prerequisites

Go 1.23+, Rust stable (with the `wasm32-unknown-unknown` target), Python 3.12, Node 22, Docker, GNU make.

## Quick start

```sh
cp .env.example .env
pip install -e provenance -e agents -e redteam   # once, for make demo / redteam
make dev      # postgres, valkey, nats, minio, the Go services and the web app on :3000
make seed     # demo charity, rule v1, staff, agent delegations, test funds
make demo     # scripted end-to-end run: agents, gateway, blocked attack, browser-style verification
make redteam  # 22 attacks against the real services; fails if any succeeds
make test     # all unit tests
```

## Run records (fill in for judging)

| Item | Value | Explorer link |
|---|---|---|
| Anchor contract | | |
| Delegations contract | | |
| Treasury contract | | |
| Deposit tx | | |
| Delegation register / revoke tx | | |
| Successful pay tx | | |
| Rejected pay tx | | |
| Anchor txs | | |

## Licence

Apache-2.0. See [LICENSE](LICENSE).
