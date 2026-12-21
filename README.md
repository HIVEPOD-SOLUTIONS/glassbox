# Glassbox

An open trust layer that gives every AI model, agent action and payment a signed receipt on a
public, append-only log anyone can verify. First application: aid disbursement. Charities
publish eligibility rules as code, AI agents handle intake and payouts within signed limits,
and donors can trace every dollar.

> **Status.** Glassbox is running on the **ME Hub testnet** (`mechain_400-1`) at https://glassbox.hivepoddigitalsolutions.tech
> (Docker Compose on one AWS instance, Postgres on Aiven). Four contracts are deployed and in use: the treasury, the delegations
> registry, the anchor and a test stablecoin (tUSD). A donor can sign up with a passkey, give from a wallet whose network fees the
> charity pays through fee grants, and a recipient was paid from the treasury by the payout agent, all on chain. Every record is on a
> public log whose checkpoints are anchored on chain; [Run records](#run-records) lists the transactions and how to check each one.
> The test network has no real stablecoin, so tUSD is a test token with no market value, and the mobile-money partner behind top-ups
> is a sandbox. **Not run for real**: the four mobile-money payout rails ([docs/payout-rails.md](docs/payout-rails.md)), Nitro
> attestation ([docs/attestation.md](docs/attestation.md)), a Kubernetes cluster, SMS through SNS, and any mainnet. The full spec is in
> [docs/reference/Glassbox_Build_Specification.pdf](docs/reference/Glassbox_Build_Specification.pdf).

## Screenshots

The public pages of the live app (taken with `scripts/screenshots.sh`; staff and donor screens need a sign-in and are not shown).

| | |
|---|---|
| ![Home](docs/screenshots/home.png)<br>**Home** | ![Donate](docs/screenshots/donate.png)<br>**Donate**: give from a wallet or by mobile money |
| ![Find help](docs/screenshots/find-help.png)<br>**Find help** | ![Apply](docs/screenshots/apply.png)<br>**Apply**: the rule decides, and proof of need can be attached |
| ![Rules](docs/screenshots/rules.png)<br>**Rules**: eligibility as published code | ![Fairness](docs/screenshots/fairness.png)<br>**Fairness**: the decisions in aggregate |
| ![Ledger](docs/screenshots/ledger.png)<br>**Ledger**: every signed record, filterable | ![Verify](docs/screenshots/verify.png)<br>**Verify**: checked in your browser |
| ![Network](docs/screenshots/network.png)<br>**Network**: the log, the chain and the contracts, live | ![Models](docs/screenshots/models.png)<br>**Models**: what ran, with receipts |

## Design principles

- **The rule decides, not the AI.** Models extract facts, the applicant confirms them, a signed CEL rule decides.
- **Agents only do what a signed permission allows.** Every tool call goes through the gateway.
- **Everything important is logged and signed.** Every action an agent takes is a signed record, except a read-only poll for work that the gateway allows (`log_allowed: false` in the tool's manifest); a refused call is always recorded.
- **No personal data in public.** The log holds hash commitments only.
- **Pluggable connectors.** ME Network is the first anchor and payout connector.

## Layout

| Path | Language | What |
|---|---|---|
| `lib/` | Go | Shared: RFC 8785 JCS, did:key signing, log records, RFC 6962 Merkle proofs, Biscuit delegations |
| `services/log` | Go | Transparency log (RFC 6962 tree, file store, tiles), signed checkpoints, proofs |
| `services/api` | Go | Cases, rules, donations, appeals, tracking; donor accounts and wallets, the mobile-money ramp, notifications (email, text, push), repeat-applicant checks, proof of need |
| `services/gateway` | Go | MCP proxy, policy checks, sandbox runner; signs the treasury payment for each approved payout |
| `services/anchor` | Go | Anchors checkpoints to ME Network |
| `services/chainsync` | Go | Registers money delegations on chain from the public log, keeps fee accounts funded within a budget, mirrors chain admin events into the log (dry run by default; see docs/kms.md) |
| `crates/delegation` | Rust | Biscuit issue / verify / attenuate, revocation |
| `crates/verifier` | Rust to WASM | Whole-log, signature and Merkle-proof checks in the browser |
| `crates/delegation-wasm` | Rust to WASM | Reads and tests delegation tokens in the browser |
| `crates/attest`, `lib/attest` | Rust to WASM, Go | Verify AWS Nitro Enclave attestation documents (COSE, X.509 chain to the pinned AWS root, PCR policy) in the browser and on the server, against shared cross-language vectors |
| `enclave/` | Python | Reference Nitro Enclave application and vsock proxy for attested inference (cannot be run without a Nitro instance) |
| `contracts/` | CosmWasm (Rust) | anchor, delegations, treasury (native coin or an MRC20 token), multisig and the tUSD test stablecoin (`contracts/build.sh`; deployed on the ME Hub testnet, see [Run records](#run-records)) |
| `agents/` | Python | intake, payout, support (verification and reporting are grant-phase, not built). The payout agent runs on the server as `payout-agent`, and the message reader behind the Apply page as `intake` ([docs/intake.md](docs/intake.md)); both use `agents/Dockerfile` |
| `redteam/` | Python | Attack corpus (YAML) and harness |
| `provenance/` | Python | Model manifests, inference receipts, signing CLI, shared record formats |
| `web/` | TypeScript / Next.js | Donor, recipient and charity screens, the ledger explorer, the network page and the in-browser verifier |
| `deploy/` | Compose, Caddy | The server's compose file, Caddyfile and env template (`deploy/vm.env.example`); CI builds six images and rolls them out |
| `scripts/` | shell | `with-stack.sh` (a local stack without Docker), `e2e.sh`, `screenshots.sh` |
| `specs/` | JSON Schema | Log records, approvals, receipts, manifests, rules |
| `infra/` | Terraform, k8s | AWS keys, IAM and secrets; VPC, Postgres and EKS (both validated, never applied); hardened manifests (see docs/hosting.md) |

## Backend notes

- **Deviations from the spec**: Biscuit tokens are issued and checked in Go (`lib/delegation`) instead of the Rust
  crate, and amounts in tokens are integer cents (`amount_cents`). The log is a local append-only file, not
  Tessera on S3. The tool runner is in-process (timeout and secret scoping only); gVisor isolation, Cedar
  policy is not implemented. Valkey (a cache, [docs/valkey.md](docs/valkey.md)) and NATS JetStream (event notifications, [docs/nats.md](docs/nats.md)) are optional and off by default. Staff sign in with a passkey (`STAFF_AUTH=passkey|both`, see [docs/passkeys.md](docs/passkeys.md)) or, by default, a shared token plus `X-Staff-Id`.
- **ME Network is live on the testnet.** The anchor service (`ANCHOR_CHAIN=me`) and the gateway's payout rail (`PAYOUT_RAIL=me`) sign and submit
  CosmWasm transactions through `lib/chain`. `lib/chain/cmd/chainctl` deploys the contracts, registers and revokes delegations, hands the admin role
  to a multisig, and mints, reads and transfers tUSD (every sending command prints a plan and needs `--yes` and `ME_EXPECT_CHAIN_ID`). Signing keys
  are in AWS KMS. The steps that were run, and the settings, are in [docs/stablecoin-testnet-runbook.md](docs/stablecoin-testnet-runbook.md) and
  [docs/me-testnet.md](docs/me-testnet.md); the items in [docs/verify-checklist.md](docs/verify-checklist.md) that need a live run are still open.
  Chain payouts need a recipient `payout_address`. The Hub's ME ID module can be required for recipients (`treasury.require_me_id`,
  `ME_ID_REQUIRED=1`): it is off on this deployment, so a payment to an address without an ME ID is allowed.
- **People and messages.** Donors have passkey accounts with a wallet each; the charity pays their network fees by fee grant, so a donor needs only the token
  ([docs/donor-accounts.md](docs/donor-accounts.md), [docs/stablecoin.md](docs/stablecoin.md), [docs/ramp.md](docs/ramp.md)). Applicants, donors and staff each choose
  whether to be told about events by email, text or browser push; nothing is on until the person switches it on ([docs/notifications.md](docs/notifications.md)).
  A person supported recently who applies again goes to a reviewer ([docs/repeat-applicants.md](docs/repeat-applicants.md)), and applicants can attach proof of
  need, kept encrypted in the database or in S3 and open only to reviewers ([docs/evidence.md](docs/evidence.md)).
- **Dev keys**: `GLASSBOX_DEV_KEYS=1` derives insecure keys for every role. Never use it outside local development.
  Production keys go in AWS KMS (`GLASSBOX_KEY_PROVIDER=aws-kms`, see [docs/kms.md](docs/kms.md); tested against a fake, not yet run on real AWS).
  Shared secrets (`INTERNAL_TOKEN`, `STAFF_TOKEN`, `DATABASE_URL`) can come from AWS Secrets Manager with `GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager`
  (rotation without restart), the Python signers and agents follow the same rules (`pip install -e "./provenance[aws]"`), and `infra/terraform/aws` creates
  the AWS side (validated, never applied). An optional API-side ME ID check (`ME_ID_REQUIRED=1`) refuses chain payouts to addresses without an active ME ID.
- **Agents**: the intake agent can use an OpenAI-compatible model when `MODEL_NAME`/`MODEL_BASE_URL`/`MODEL_DIGEST` are set, otherwise a deterministic
  rule-based extractor that says so in every receipt. Receipts are `unattested`. No model server is bundled. The Apply page's message reader (which pre-fills the
  facts from what an applicant writes, for them to check) runs the rule-based extractor only, so the text never leaves the server, unless `INTAKE_READER=model` is
  set on purpose: [docs/intake.md](docs/intake.md).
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
make redteam  # 23 attacks against the real services; fails if any succeeds
make test     # all unit tests
```

## Run records

All on `mechain_400-1`. Each link is the testnet node's own answer, so you can check it without trusting this page
(`https://beta-hub-1317.explorer-testnet.me`; a transaction answers with `"code": 0` when it succeeded).

| Item | Value | Check it |
|---|---|---|
| Anchor contract (code 200) | `me1awy02qhqkvyvvd9cl44n7gzr9w20hr7qhd7k9gzmxwerst3nhnsq8wr0vn` | [contract](https://beta-hub-1317.explorer-testnet.me/cosmwasm/wasm/v1/contract/me1awy02qhqkvyvvd9cl44n7gzr9w20hr7qhd7k9gzmxwerst3nhnsq8wr0vn) |
| Delegations contract (code 201) | `me1pa3r57x5jpwxnff48vcznn6nvcsyx587vup96xwgdd8y0ssnawkshf39k9` | [contract](https://beta-hub-1317.explorer-testnet.me/cosmwasm/wasm/v1/contract/me1pa3r57x5jpwxnff48vcznn6nvcsyx587vup96xwgdd8y0ssnawkshf39k9) |
| Stablecoin, tUSD (code 202) | `me1lz05uuudpwl6ws9dtku3mvs5kefm0wme9hg07q2ulvf8gwdud35qm7y4jv` | [contract](https://beta-hub-1317.explorer-testnet.me/cosmwasm/wasm/v1/contract/me1lz05uuudpwl6ws9dtku3mvs5kefm0wme9hg07q2ulvf8gwdud35qm7y4jv) |
| Treasury contract (code 203) | `me185z4fh9p98vczpgt8q75s6tnquvesg8lsqfktkthstj7xhmuc8kssxvx2x` | [contract](https://beta-hub-1317.explorer-testnet.me/cosmwasm/wasm/v1/contract/me185z4fh9p98vczpgt8q75s6tnquvesg8lsqfktkthstj7xhmuc8kssxvx2x) |
| Deposit tx: a donor's $10 tUSD gift into the treasury, fee paid by a fee grant (block 5931466) | `0456B0145698F279761F71757FB5812B08D4506A8FBFCBA196631816BB6161CC` | [tx](https://beta-hub-1317.explorer-testnet.me/cosmos/tx/v1beta1/txs/0456B0145698F279761F71757FB5812B08D4506A8FBFCBA196631816BB6161CC) |
| Delegation register tx: the payout agent's permission, $500 per payment and $1,000 a day (block 5932414) | `DB83440B5AACF1E6433F97D377257C671FB0AC9C9ADB44C87BB03EEBFD182337` | [tx](https://beta-hub-1317.explorer-testnet.me/cosmos/tx/v1beta1/txs/DB83440B5AACF1E6433F97D377257C671FB0AC9C9ADB44C87BB03EEBFD182337) |
| Successful pay tx: $2 to a recipient, sent by the payout agent (block 5933054) | `DB7E32A7F6121767CAFA6D978D2274881F0A1C3172FF26E56DC76A0F91272CE7` | [tx](https://beta-hub-1317.explorer-testnet.me/cosmos/tx/v1beta1/txs/DB7E32A7F6121767CAFA6D978D2274881F0A1C3172FF26E56DC76A0F91272CE7) |
| Failed pay attempt: out of gas (`code 11`), retried by the agent and paid (block 5933048) | `F6EB53544B3F085DDC4C99C2C50F54FC600E1DD1B9F81FE3B17B469F1AC875CC` | [tx](https://beta-hub-1317.explorer-testnet.me/cosmos/tx/v1beta1/txs/F6EB53544B3F085DDC4C99C2C50F54FC600E1DD1B9F81FE3B17B469F1AC875CC) |
| Rejected pay tx | none on the live chain. A payment the permission or the approval does not allow is refused by the gateway before anything is sent and is recorded as a `gateway.block` record; the live log has none yet, and the red-team suite covers them | [Ledger, Blocked filter](https://glassbox.hivepoddigitalsolutions.tech/explorer) |
| Anchor txs | 214 checkpoints anchored so far, one every few minutes; the newest when this was written: `E7944FC77F082E5340701899A6DF08D3D4175D14A059050F8E723AF0F945D265` (block 5945632, an `anchor` call on the anchor contract) | [tx](https://beta-hub-1317.explorer-testnet.me/cosmos/tx/v1beta1/txs/E7944FC77F082E5340701899A6DF08D3D4175D14A059050F8E723AF0F945D265) |

## Licence

Apache-2.0. See [LICENSE](LICENSE).
