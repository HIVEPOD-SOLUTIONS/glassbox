# Glassbox

An open trust layer that gives every AI model, agent action and payment a signed receipt on a
public, append-only log anyone can verify. First application: aid disbursement. Charities
publish eligibility rules as code, AI agents handle intake and payouts within signed limits,
and donors can trace every dollar.

> Status: scaffold only. The full spec is in
> [docs/reference/Glassbox_Build_Specification.pdf](docs/reference/Glassbox_Build_Specification.pdf).
> ME Network items that must be confirmed before writing contracts are in
> [docs/verify-checklist.md](docs/verify-checklist.md).

## Design principles

- **The rule decides, not the AI.** Models extract facts, the applicant confirms them, a signed CEL rule decides.
- **Agents only do what a signed permission allows.** Every tool call goes through the gateway.
- **Everything important is logged and signed.**
- **No personal data in public.** The log holds hash commitments only.
- **Pluggable connectors.** ME Network is the first anchor and payout connector.

## Layout

| Path | Language | What |
|---|---|---|
| `services/log` | Go | Transparency log (Tessera tiles), checkpoints, proofs |
| `services/api` | Go | Cases, rules, donations, appeals, tracking |
| `services/gateway` | Go | MCP proxy, policy checks, sandbox runner |
| `services/anchor` | Go | Anchors checkpoints to ME Network |
| `crates/delegation` | Rust | Biscuit issue / verify / attenuate, revocation |
| `crates/verifier` | Rust to WASM | Signature and inclusion-proof checks in the browser |
| `contracts/` | CosmWasm or Solidity (TBD) | anchor, delegations, treasury |
| `agents/` | Python | intake, payout, support, verification |
| `redteam/` | Python | Attack corpus (YAML) and harness |
| `provenance/` | Python | Model manifests, signing CLI |
| `web/` | TypeScript / Next.js | Donor, recipient, charity, explorer |
| `specs/` | JSON Schema | Log records, approvals, receipts, manifests, rules |
| `infra/` | Terraform, k8s | Deployment |

## Prerequisites

Go 1.23+, Rust stable (with the `wasm32-unknown-unknown` target), Python 3.12, Node 22, Docker, GNU make.

## Quick start

```sh
cp .env.example .env
make dev      # postgres, valkey, nats, minio + services
make seed     # demo charity, rule v1, staff, agents, test funds
make demo     # scripted end-to-end demo
make test     # all unit tests
make redteam  # attack suite; fails if any attack succeeds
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
