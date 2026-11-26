# contracts

Three CosmWasm contracts (Rust) for the ME Network RollApp. The VM choice is recorded in
[ADR 0002](../docs/adr/0002-cosmwasm-contracts.md). **Not yet verified:** that the ME RollApp runs
CosmWasm. Nothing here has been deployed anywhere; chain id, endpoints and token are unknown.

This is its own Cargo workspace (own `Cargo.lock`, excluded from the root workspace).

```
cd contracts
cargo test
cargo fmt --check && cargo clippy --all-targets
cargo build --release --target wasm32-unknown-unknown   # .cargo/config.toml adds --import-undefined
```

The treasury enforces the same checks as the gateway, so even a fully compromised server cannot pay
more than the signed limits, pay a case twice, or redirect funds. No floating point is used anywhere.

## glassbox-anchor

```
Instantiate { operators: [addr], log_pubkey: Binary /* 32-byte ed25519 */ }
Anchor { log_id, size: u64, root: "sha256:<64 lowercase hex>", signed_note: String, sig: Binary }
  - operators only
  - size must be greater than the last anchored size for that log_id
  - signed_note must be "glassbox-log/{log_id}\n{size}\n{root}\n{ts}\n" (any ts)
  - sig must be a valid ed25519 signature over signed_note by log_pubkey
  - emits event "glassbox_anchor" { log_id, size, root }  (chain shows it as wasm-glassbox_anchor)
Latest { log_id } -> { size, root, height, time }      At { log_id, size } -> Option<Checkpoint>
```

A test anchors a checkpoint signed by Go (`lib/testdata/vectors.json`).

## glassbox-delegations

```
Instantiate { admins: [addr] }
Register { id, agent, token_hash: "sha256:<hex>", caps: { per_tx_cents, per_period_cents, period_secs }, expires: Timestamp }
Revoke { id }                 // immediate
Get { id } -> { agent, token_hash, caps, expires, revoked }
```

Admin only (charity admins). Caps are integer US cents.

## glassbox-treasury

```
Instantiate { denom, rules_pubkey: Binary, delegations: addr, units_per_cent: Uint128 }
Deposit { donation_ref, program }            // funds of the configured denom attached
Pay { case_id, amount_usd: "180.5", recipient, salt: Binary, delegation_id,
      approval: { case_id, amount_usd, recipient_commitment, decision_leaf, expires, sig } }
Balance {} | Payout { case_id } | PeriodSpent { delegation_id }
```

`Pay` checks, all required:

1. delegation exists, is not revoked, not expired, and the sender is its agent
2. approval signature: ed25519 by `rules_pubkey` over the RFC 8785 bytes of the approval without
   `sig`. `amount_usd` is a decimal lexeme (`180`, `180.5`; no exponent, no trailing zeros, at most
   2 decimals) spliced into the canonical bytes raw, since floats are forbidden on chain
3. approval.case_id == case_id and the approval amount equals the requested amount
4. `recipient_commitment == "sha256:" + hex(sha256(salt || recipient || case_id))`
5. approval not expired (valid up to and including `expires`, RFC 3339)
6. amount <= per_tx cap, and spend inside the rolling `period_secs` window + amount <= per_period cap
7. the case has never been paid

Effects: bank send of `amount * 100 * units_per_cent` base units, payout recorded, event
`glassbox_payout` { case_id, amount, denom, recipient }.

The treasury reads the delegations contract through a mirrored `Get` query type; the tests run
against the real delegations contract so any drift fails.

## Tests

`cargo test` runs 37 tests (cw-multi-test): every treasury check above including double-pay, expiry
and validity at the expiry instant, per-tx cap, cap evasion by splitting, the window rolling off,
wrong recipient and salt, wrong sender, revoked/expired/unknown delegation, bad signature, a
different case, amount mismatch; anchor and delegations access control and state. A drift test
verifies the Go-signed approval in `lib/testdata/vectors.json` against the contract's canonical bytes
(and that a tampered amount fails).

## Not done

- Deployment, and any transaction signing from Go (`services/anchor` `Anchor` stays unimplemented;
  `Lookup` is a real read-only query of the standard Cosmos REST endpoint).
- Treasury admin controls (rotating the rules key, pausing) are deliberately absent for now: the
  config is fixed at instantiate. Decide governance before real money (see docs/verify-checklist.md).
- Wasm artifacts are plain `cargo build` output, not optimized with `wasm-opt` or CosmWasm's
  optimizer; no `cosmwasm-check` has been run.
