# ADR 0002: CosmWasm (Rust) for the on-chain contracts

- Status: accepted as the design target; one assumption still to verify (below)
- Date: 2026-11-26

## Context

The three contracts (anchor, delegations, treasury) were specified in `contracts/README.md` without
deciding which VM the ME Network RollApp runs. The spec was already written as CosmWasm
`ExecuteMsg`/`QueryMsg` types.

## Decision

Write the contracts in Rust for CosmWasm, in their own Cargo workspace under `contracts/`
(excluded from the root workspace so the wasm32 build profile and lockfile stay separate).

Reasons:

- The README spec is already CosmWasm-shaped.
- The repo is already Rust and Go, so the toolchain is reused and no Solidity/Foundry stack is added.
- `cosmwasm-std` provides `ed25519_verify` natively. The treasury needs it to verify the rules
  service's payout approval, and the anchor needs it to verify the log's checkpoint signature.
  Both keys are ed25519 across the rest of the system, so no new key type is introduced.

## What is assumed and NOT verified

- **That the ME RollApp runs CosmWasm.** We could not confirm this from ME's documentation. If it
  runs EVM only, these contracts do not deploy as written and the three contracts would be rewritten
  (the specs, tests' scenarios and the Go lookup's event parsing carry over; the code does not).
- The chain id, bech32 prefix, gas denom, RPC/REST endpoints, token and the way ME ID identities
  map to addresses. Nothing here depends on guesses about them: the contracts take the operator and
  admin addresses, the payout denom and `units_per_cent` as instantiate parameters.
- That the chain exposes the standard Cosmos REST endpoint `/cosmos/tx/v1beta1/txs/{hash}`, which
  the read-only lookup in `services/anchor/me.go` uses. Nothing has been deployed or run against a
  real chain; all tests are in-process (`cw-multi-test`) or against a fake HTTP server.

## Design points that go beyond the original spec

- Anchor: the contract stores the log's ed25519 public key and verifies the signature over the
  checkpoint note itself, so a compromised operator cannot anchor a root the log never signed.
- Treasury: reproduces the gateway's checks on chain. The approval is verified over RFC 8785 bytes
  with the amount carried as a decimal lexeme and spliced in raw, because floats are forbidden in
  CosmWasm. The recipient is bound by the existing commitment
  `sha256(salt || recipient || case_id)`, so no protocol change was needed. A test checks the
  contract's canonical bytes against the Go-signed vector in `lib/testdata/vectors.json`.
- Money is integer US cents on chain, converted to token base units by a configured `units_per_cent`.
- The period cap is a rolling window of `period_secs`, stored as (time, cents) entries.

## Consequences

- If ME turns out to be EVM-only, this ADR is superseded.
- Writing to the chain (the anchor service's `Anchor`) still needs Cosmos transaction signing and the
  chain parameters above; it stays unimplemented and says so.
