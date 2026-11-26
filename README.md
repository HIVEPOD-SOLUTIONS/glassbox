# Glassbox

An open trust layer that gives every AI model, agent action and payment a signed receipt on a
public, append-only log anyone can verify. First application: aid disbursement. Charities
publish eligibility rules as code, AI agents handle intake and payouts within signed limits,
and donors can trace every dollar.

> Status: the Go services, web app, Python agents, red-team suite and provenance CLI are built and tested
> locally. The three contracts are written and tested for CosmWasm ([ADR 0002](docs/adr/0002-cosmwasm-contracts.md)), but
> **nothing has run on a real chain**: whether the ME RollApp runs CosmWasm is still to verify in
> [docs/verify-checklist.md](docs/verify-checklist.md). **Not built / blocked:** real payments, submitting anchors to ME
> (needs the chain's transaction-signing parameters), hardware-attested inference, passkey sign-in, and Terraform.
> Local runs simulate the payout rail and anchor chain. The full spec is in
> [docs/reference/Glassbox_Build_Specification.pdf](docs/reference/Glassbox_Build_Specification.pdf).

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
| `crates/delegation` | Rust | Biscuit issue / verify / attenuate, revocation |
| `crates/verifier` | Rust to WASM | Whole-log, signature and Merkle-proof checks in the browser |
| `crates/delegation-wasm` | Rust to WASM | Reads and tests delegation tokens in the browser |
| `contracts/` | CosmWasm (Rust) | anchor, delegations, treasury (tested in-process; not deployed) |
| `agents/` | Python | intake, payout, support (verification and reporting are grant-phase, not built) |
| `redteam/` | Python | Attack corpus (YAML) and harness |
| `provenance/` | Python | Model manifests, inference receipts, signing CLI, shared record formats |
| `web/` | TypeScript / Next.js | Donor, recipient, charity, explorer |
| `specs/` | JSON Schema | Log records, approvals, receipts, manifests, rules |
| `infra/` | Terraform, k8s | Deployment |

## Backend notes

- **Deviations from the spec**: Biscuit tokens are issued and checked in Go (`lib/delegation`) instead of the Rust
  crate, and amounts in tokens are integer cents (`amount_cents`). The log is a local append-only file, not
  Tessera on S3. The tool runner is in-process (timeout and secret scoping only); gVisor isolation, Cedar
  policy, NATS events and Valkey are not implemented. Staff auth is a shared token plus `X-Staff-Id`, standing in for passkeys.
- **Not wired to ME Network**: `MEConnector` and `MEAnchorer` refuse until the items in
  [docs/verify-checklist.md](docs/verify-checklist.md) are confirmed. Local runs use a simulated payout rail and a mock anchor chain.
- **Dev keys**: `GLASSBOX_DEV_KEYS=1` derives insecure keys for every role. Never use it outside local development.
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
