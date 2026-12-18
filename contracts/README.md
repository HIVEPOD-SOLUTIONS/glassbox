# contracts

Three CosmWasm contracts (Rust) for the ME Network RollApp, plus an optional admin multisig and a small shared crate
(`common`, the cw2 version check every `migrate` runs). The VM choice is recorded in
[ADR 0002](../docs/adr/0002-cosmwasm-contracts.md). **Not yet verified:** that the ME RollApp runs
CosmWasm. Nothing here has been deployed anywhere; chain id, endpoints and token are unknown.

This is its own Cargo workspace (own `Cargo.lock`, excluded from the root workspace).

```
cd contracts
cargo test
cargo fmt --check && cargo clippy --all-targets
./build.sh      # compliant wasm (4 contracts, name section stripped) -> contracts/artifacts/*.wasm + checksums.txt, then the wasm checks
```

Do not use a plain `cargo build --release --target wasm32-unknown-unknown` with current stable
Rust for anything you intend to upload: see "Target chain and versions".

The treasury enforces the same checks as the gateway, so even a fully compromised server cannot pay
more than the signed limits, pay a case twice, or redirect funds. No floating point is used anywhere.

## glassbox-anchor

```
Instantiate { operators: [addr], log_pubkey: Binary /* 32-byte ed25519 */,
              admin?: addr, delay_secs?: u64 }        // admin and delay optional; no admin = immutable
Anchor { log_id, size: u64, root: "sha256:<64 lowercase hex>", signed_note: String, sig: Binary }
  - operators only
  - size must be greater than the last anchored size for that log_id
  - signed_note must be "glassbox-log/{log_id}\n{size}\n{root}\n{ts}\n" (any ts)
  - sig must be a valid ed25519 signature over signed_note by log_pubkey
  - emits event "glassbox_anchor" { log_id, size, root }  (chain shows it as wasm-glassbox_anchor)
Latest { log_id } -> { size, root, height, time }      At { log_id, size } -> Option<Checkpoint>
Config {} -> { operators, log_pubkey, admin, delay_secs, pending_log_key, pending_admin }
UpdateOperators { add: [addr], remove: [addr] }   // admin, immediate; the list cannot become empty
ProposeLogKey { pubkey } / CancelLogKey {}        // admin; effective after delay_secs
ApplyLogKey {}                                    // anyone, once effective; the old key is refused from then on
ProposeAdmin { new_admin: addr }                  // admin (0.2.0 and later); nothing changes until that address sends AcceptAdmin
AcceptAdmin {}                                    // the proposed address (normally a new multisig, through one of its proposals)
```

Admin actions emit one `glassbox_admin` event (`wasm-glassbox_admin`): `contract`, `action`, `by` and details.

`Migrate {}` (the CosmWasm admin set at instantiate; empty message): see "Upgrades" below.

A test anchors a checkpoint signed by Go (`lib/testdata/vectors.json`).

## glassbox-delegations

```
Instantiate { admins: [addr] }
Register { id, agent, token_hash: "sha256:<hex>", caps: { per_tx_cents, per_period_cents, period_secs }, expires: Timestamp }
Revoke { id }                 // immediate
UpdateAdmins { add: [addr], remove: [addr] }   // any current admin; never empty; removing a non-admin is an error
Get { id } -> { agent, token_hash, caps, expires, revoked }      Config {} -> { admins }
Migrate {}                                                        // the CosmWasm admin; see "Upgrades"
```

Admin only (charity admins). Caps are integer US cents.

## glassbox-treasury

```
Instantiate { denom, rules_pubkey: Binary, delegations: addr, units_per_cent: Uint128,
              // all optional with a serde default; with no `admin` the contract is immutable as before
              admin, pausers: [addr], reserve, delay_secs, sweep_delay_secs,
              global_cap_cents, global_window_secs, max_rate_change_bps,
              require_me_id: bool /* default false */, min_kyc: u8 /* 0 to 5, default 1 */ }
Deposit { donation_ref, program }            // funds of the configured denom attached
Pay { case_id, amount_usd: "180.5", recipient, salt: Binary, delegation_id,
      approval: { case_id, amount_usd, recipient_commitment, decision_leaf, expires, sig } }
Balance {} | Payout { case_id } | PeriodSpent { delegation_id }
Config {} | Paused {} | GlobalSpent {}
```

Admin messages (see "Admin controls" below and `docs/decisions/treasury-admin.md`):
`Pause`, `Unpause`, `ProposeRulesKey`/`CancelRulesKey`/`ApplyRulesKey`, `ProposeSweep`/`CancelSweep`/`ExecuteSweep`,
`SetGlobalCap`, `ProposeGlobalCap`/`ApplyGlobalCap`/`CancelGlobalCap`, `ProposeRate`/`ApplyRate`/`CancelRate`,
`ProposeAdmin`/`AcceptAdmin`, and the settings that used to be fixed at instantiate: `UpdatePausers{add, remove}`,
`ProposeReserve{address}`/`ApplyReserve`/`CancelReserve`, `ProposeDelays{delay_secs, sweep_delay_secs}`/`ApplyDelays`/`CancelDelays`,
`ProposeMeIdPolicy{require, min_kyc}`/`ApplyMeIdPolicy`/`CancelMeIdPolicy`.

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
8. payments are not paused, and the amount fits the treasury-wide rolling cap when one is configured (checked with 6)
9. when `require_me_id` is on: the recipient has an ACTIVE ME ID of KYC level at least `min_kyc`, answered by the Hub's DID
   module (see "ME ID on chain"); any failure refuses the payment

Effects: bank send of `amount * 100 * units_per_cent` base units, payout recorded, event
`glassbox_payout` { case_id, amount, denom, recipient }, plus a plain `case_id` response attribute (it lands in the
`wasm` event, which the REST tx search can query as `wasm.case_id=<id>`; the hyphenated `wasm-glassbox_payout` cannot be searched).

### Admin controls

Optional and off by default (no `admin` at instantiate = nothing can change the contract). Written to be configured, not
assumed: **every value (admin, pausers, reserve, delays, caps, rate bound) is still to be ratified by the owner.**
Details, suggested values and limits are in `docs/decisions/treasury-admin.md`.

| message | who | effect |
|---|---|---|
| `Pause {}` / `Unpause {}` | admin or a pauser / admin only | `Pay` fails while paused; deposits, queries, sweeps and admin changes work |
| `ProposeRulesKey` / `Cancel` / `Apply` | admin / admin / anyone once `delay_secs` has passed | replaces `rules_pubkey`; old-key approvals refused from the apply; one pending change |
| `ProposeSweep{amount}` / `Cancel` / `ExecuteSweep` | admin / admin / anyone after `sweep_delay_secs` | pays the `reserve` fixed at instantiate, never a caller-chosen address |
| `SetGlobalCap` | admin | immediate, only if it does not raise the cap or change the window |
| `ProposeGlobalCap` / `Apply` / `Cancel` | admin / anyone after `delay_secs` / admin | any cap change, delayed |
| `ProposeRate` / `Apply` / `Cancel` | admin / anyone after `delay_secs` / admin | within `max_rate_change_bps` of the current rate, checked at propose and at apply |
| `ProposeAdmin` / `AcceptAdmin` | admin / the proposed address | two-step handover |
| `UpdatePausers{add, remove}` | admin | immediate (a pauser can only stop payments); at most 32; removing a non-pauser is an error |
| `ProposeReserve{address}` / `Apply` / `Cancel` | admin / anyone after `sweep_delay_secs` / admin | the sweep destination never changes faster than a sweep can be noticed |
| `ProposeDelays{delay_secs, sweep_delay_secs}` / `Apply` / `Cancel` | admin / anyone once due / admin | a change that SHORTENS a delay waits the longest current delay it shortens; one that only lengthens waits `delay_secs`; no delay above 365 days |
| `ProposeMeIdPolicy{require, min_kyc}` / `Apply` / `Cancel` | admin / anyone after `delay_secs` / admin | whether `Pay` requires the recipient's ME ID, and the minimum KYC level (0 to 5) |

Each emits one `glassbox_admin` event (`action`, `by`, details such as `effective_at`): the on-chain audit trail.
Mirroring it into the public transparency log is not built (the event on chain is already public; the log needs a new record type and a relay).
Not built: donor refunds (none by decision).

The treasury reads the delegations contract through a mirrored `Get` query type; the tests run
against the real delegations contract so any drift fails.

### ME ID on chain

`src/me_id.rs`. With `require_me_id` on, `Pay` issues `QueryRequest::Stargate { path: "/metaearth.did.Query/Did", data }`
(written out as JSON by hand, so the contract does not need cosmwasm-std's `stargate` feature and declares no required capability),
where `data` is the hand-encoded protobuf `QueryDid{address = 1}`; it parses the `QueryDidResponse` with a hand-written parser
(no dependency; field order, unknown fields, varints, lengths and UTF-8 handled; groups, truncation, overflowing varints, enums
beyond int32, a wrong wire type on a known field all refused) and requires `status == ACTIVE (1)`, `kycLevel >= min_kyc` and
`address == recipient`. It **fails closed**: a query error (including "unsupported stargate query"), an empty or unparsable answer,
a missing `DidInfo`, a different address, an inactive DID or a low level each refuse the payment with a distinct error.
The definitions come from the Hub's published `metaearth/did/query.proto` and `did.proto` (retrieved 2026-11-27):

```
service Query { rpc Did(QueryDid) returns (QueryDidResponse) }       // path /metaearth.did.Query/Did
message QueryDid { string address = 1; }      message QueryDidResponse { DidInfo info = 1; }
message DidInfo { string did = 1; string address = 2; string pubkey = 3; DidStatus status = 4; string regionId = 5;
                  KycLevel kycLevel = 6; string sub_account = 7; }
```

**Verified against the published proto only, not against the live Hub.** `lib/chain_vectors_settings_test.go` builds these messages with
the Go protobuf runtime (dynamic messages from the definitions above) and writes the bytes to `lib/testdata/chain-vectors.json`
(`me_id`); the contract's tests consume those exact bytes. That the Hub whitelists the path for contracts is a claim of a
third-party project (leash-id); nobody has called it from a contract on the live chain. On stock wasmd (no DID module) a treasury that
requires an ME ID refuses every payment.

## Upgrades

Anchor, delegations and treasury have `migrate(MigrateMsg {})`: it requires the cw2 record written at instantiate to name the same
contract (another contract's state is refused), refuses a stored version higher than the code's (no downgrades; the same version is
allowed), records the new version, and changes no state yet. `common/` holds that check. An instance created before cw2 versioning
cannot be migrated. The CosmWasm-level migrate admin is the chain admin set at instantiate (`deploy.json` top-level `admin`, or the
multisig); `chainctl migrate` does it programmatically.

## glassbox-multisig

`contracts/multisig`: the audited cw-plus `cw3-fixed-multisig` 1.1.2 (newest release compatible with cosmwasm-std 1.5; builds under
Rust 1.81.0) through its library interface, with entry points, a no-zero-weight and no-duplicate-voter check at instantiate, and its
own cw2 name. Messages are the library's: `Propose { title, description, msgs: [CosmosMsg], latest? }` (members only; the proposer's
vote is a yes), `Vote { proposal_id, vote }`, `Execute { proposal_id }` (anyone, once passed; sends the messages as the multisig),
`Close { proposal_id }`; instantiate takes `voters`, a `threshold` (`absolute_count`) and `max_voting_period`. It executes any
`CosmosMsg::Wasm` (so it pauses the treasury, rotates keys, migrates) and holds no authority itself. Membership is fixed. No
`migrate`, no CosmWasm admin. `chainctl deploy` deploys it first when `deploy.json` has a `multisig` section.

## Tests

`cargo test` runs 163 tests: 156 contract tests (anchor 19, delegations 14, treasury 92, glassbox-common 2, multisig 12, Go-vector tests 17;
cw-multi-test) and 7 wasm checks (`wasm-check`, see below; they print SKIP and pass when `artifacts/` is absent). Every treasury check above including double-pay, expiry
and validity at the expiry instant, per-tx cap, cap evasion by splitting, the window rolling off,
wrong recipient and salt, wrong sender, revoked/expired/unknown delegation, bad signature, a
different case, amount mismatch; every admin branch (who may, the delays, one pending change, old-key refusal,
sweep destination, the global cap across delegations and its rolling release, the rate bound, two-step handover,
and that without an `admin` every admin message is refused); every branch of `migrate` (older, same, newer, other contract, no version,
only the CosmWasm admin) in all three contracts; every branch of the pausers, reserve, delays and ME ID policy messages; the ME ID
check through a custom Stargate handler (active, inactive, kyc low and exactly at the minimum, address mismatch, truncated and garbled
bytes, unknown fields, query error, policy off makes no query) using protobuf bytes from the real Go library; the multisig
(2-of-3 pause, outsiders, below threshold, expiry, retry after a failed inner message, rotation and sweep, weights); anchor and
delegations access control, state and rotation. A drift test
verifies the Go-signed approval in `lib/testdata/vectors.json` against the contract's canonical bytes
(and that a tampered amount fails).

## Not done

- Deployment. Go can now build and sign transactions (see "Wire format and configuration"), but
  nothing has been sent to a real chain.
- The admin values are undecided. The mechanisms (pause, rotation, sweep, caps, rate, handover, upgrades, the reserve and delays and
  pausers, the ME ID policy, the multisig) are built and tested, but who the admin is, the multisig's members and threshold, the delays
  and the caps are still to be ratified by the owner
  (`docs/decisions/treasury-admin.md`). A contract instantiated without an `admin` stays immutable.
- **The contracts have not been uploaded to any chain** (no store-code, no instantiate, no
  execute), here or anywhere. Everything below "verified in-process" is the full extent of checking.
- Not run: `cosmwasm-check`, the CosmWasm optimizer image, `wasm-opt`. `build.sh` does not need
  them; the `wasm-check` tests re-implement the cosmwasm-vm 1.4 static rules instead (see below).

## Target chain and versions

The ME Network testnet Hub (chain `mechain_400-1`) reported, from its own REST `node_info`, on
2026-11-27: **wasmd v0.43.0, wasmvm v1.4.1, cosmos-sdk v0.47.13**. wasmvm 1.4 only accepts CosmWasm
1.x contracts (`interface_version_8`); a contract built with cosmwasm-std 2.x exports a newer
marker and would very likely be refused at store-code time. So the workspace is pinned to the 1.x
line, exactly:

| crate | version | why |
| --- | --- | --- |
| `cosmwasm-std`, `cosmwasm-schema` | `=1.5.11` | 1.4.5 passes store-code but its builds abort on every instantiate under wasmvm 1.4.1 (found by running them in `lib/chain/chainsim`); 1.5.x fixes it and still emits `interface_version_8` |
| `cw-storage-plus` | `=1.2.0` | newest 1.x; requires cosmwasm-std ^1.3.3 |
| `cw-multi-test` (dev) | `=0.20.1` | accepts cosmwasm-std 1.5 |

Source changes for the port: `to_json_binary` is `to_binary` (the 1.5 rename), and tests use
`Addr::unchecked("admin")` instead of the 2.x `MockApi::addr_make` (1.x `MockApi` accepts any
normalised lowercase string of 3 to 90 characters). One `Option::is_none_or` became `map_or(true, ..)`
so the code builds on Rust 1.81. Behaviour, message formats and every test assertion are unchanged;
`lib/testdata/vectors.json` and `chain-vectors.json` are untouched. The 1.x-only API means the
code no longer uses any 2.x capability (`cosmwasm_2_0`, new `Api` methods, `StdError` variants).
Floats are forbidden by `#![deny(clippy::float_arithmetic)]` in each contract and, on the output, by the
wasm checks.

### Building wasm the Hub's VM accepts

Rust 1.96 stable emits `memory.copy` / `memory.fill` (bulk memory), which cosmwasm-vm 1.4's
`Gatekeeper` middleware rejects; since Rust 1.82 it also emits reference types and multi-value, and
cosmwasm-vm's singlepass compiler has multi-value switched off. (Read from cosmwasm-vm 1.4.1/1.4.5
`src/wasm_backend/gatekeeper.rs`, `engine.rs`, `parsed_wasm.rs` and wasmer-compiler-singlepass
4.1.2 `config.rs`.) Sign-extension operators are allowed. A stable-1.96 build fails
`cargo test -p glassbox-wasm-check` with `MemoryCopy`/`MemoryFill`.

`./build.sh` builds with the already installed **Rust 1.81.0** (LLVM 18, MVP plus sign-extension,
precompiled wasm32 std) with `--locked`, copies the files to `artifacts/` (git-ignored), writes
`artifacts/checksums.txt` (sha256) and runs the checks. Output is deterministic (same sums on
repeated builds). `GLASSBOX_WASM_MODE=buildstd` uses `nightly-2025-08-02` with `-Zbuild-std` and
`-C target-cpu=mvp`; it also passes. `Cargo.lock` was resolved with the MSRV-aware resolver
(`rust-version = "1.81"`) so the 1.81 build works. CI should run `contracts/build.sh` (it needs the
1.81.0 toolchain with the `wasm32-unknown-unknown` target) after the normal cargo steps.

`wasm-check/tests/wasm_artifacts.rs` parses each artifact with `wasmparser` and asserts: the exports
`allocate`, `deallocate`, `instantiate`, `execute`, `query`, exactly one `interface_version_8`,
the `memory` export and only known `requires_*` capabilities; imports are only the `env.*` functions
cosmwasm-vm 1.4 provides (`abort`, `db_read/write/remove/scan/next`, `addr_*`, `secp256k1_*`,
`ed25519_*`, `debug`, `query_chain`); one memory with no maximum and at most 512 pages; no float,
bulk-memory, reference-type, SIMD, atomics, tail-call or exception operators and no multi-value types;
the module validates as MVP plus sign-extension; size under 800 KiB (today about 205 to 385 KiB); anchor, delegations and
treasury export `migrate` and the multisig does not; none declares `requires_stargate`;
`checksums.txt` matches. Run alone: `cargo test -p glassbox-wasm-check` (set
`GLASSBOX_REQUIRE_WASM=1` to fail instead of skip when artifacts are missing).

### Verified in-process vs needing a real node

Verified here: logic and message formats under cw-multi-test; Go-built messages execute verbatim; the
wasm satisfies the cosmwasm-vm 1.4 static rules; and, in `lib/chain/chainsim`, the built artifacts are
stored, instantiated and exercised end to end on an in-process chain running the Hub's exact software
(wasmd v0.43.0, cosmos-sdk v0.47.13, wasmvm v1.4.1), including the VM's real rejection of stable-Rust
wasm. Still needs the live chain: its gas and block limits and any extra ante handlers, and that the
version numbers above still hold (they were read once from `node_info`). Nothing has been uploaded to a
public chain.

## Wire format and configuration

`lib/chain` (Go, module `glassbox/lib`) builds the exact JSON of each ExecuteMsg above:
`AnchorMsg(checkpoint)` (the checkpoint's `ed25519:<base64>` becomes the raw 64-byte `sig`),
`RegisterMsg`, `RevokeMsg`, `PayMsg(approval, recipient, salt, case_id, delegation_id)` and a builder for every admin
message (`TreasuryPauseMsg`, `ProposeRulesKeyMsg`, `ProposeSweepMsg`, `SetGlobalCapMsg`, `ProposeRateMsg`, `ProposeAdminMsg`,
`UpdateOperatorsMsg`, `ProposeLogKeyMsg`, `UpdateAdminsMsg`, ...). `chainctl treasury|anchor|delegations ...` sends them
(`docs/me-testnet.md`). In
`Pay`, `amount_usd` is the number lexeme the approval was signed with (`lib.JSONNumber`, what JCS
writes into the signing bytes). A cosmwasm `Timestamp` is a string of nanoseconds. `chain.Client`
signs and broadcasts them as a Cosmos transaction; it needs `RESTURL`, `ChainID`, `Bech32Prefix`,
`FeeDenom`, `FeeAmount`, `GasLimit` and a 32-byte secp256k1 key, none with a default.

`lib/testdata/chain-vectors.json` holds messages built by that Go code with the dev signers, plus
the keys and addresses the contracts need. `treasury/tests/go_chain_vectors.rs` instantiates the
contracts with those keys and executes the message bytes verbatim, then corrupts fields and expects
rejection. Regenerate after changing the builders or dev keys:

```
cd lib && GLASSBOX_WRITE_VECTORS=1 go test ./ -run TestChainVectors   # only this test: the full
                                                                      # suite would also rewrite vectors.json
cd ../contracts && cargo test
```

The tx encoding is checked against the official Cosmos SDK / wasmd types in a separate module:
`cd lib/chain/interop && GOWORK=off go test ./...` (downloads cosmos-sdk; first build is slow).

### Who calls Pay, Register and Revoke

All three now have a Go caller (still only ever run against a fake node, never a real chain):

- **Pay**: the gateway's `MEConnector` (`PAYOUT_RAIL=me`). It builds `PayMsg` from the approval the
  gateway verified, the recipient address and salt it reads from the API's internal endpoint
  `GET /internal/payouts/chain-recipient?case_id=...`, and the delegation id of the token; it signs as
  the agent's chain account (`ME_AGENT_KEY_HEX`) and returns the transaction hash as the payout
  reference only once the chain reports the transaction included and successful. Required
  environment, all without defaults: `ME_REST_URL`, `ME_CHAIN_ID`, `ME_BECH32_PREFIX`,
  `ME_FEE_DENOM`, `ME_FEE_AMOUNT`, `ME_GAS_LIMIT`, `ME_TREASURY_CONTRACT`, `ME_AGENT_KEY_HEX`
  (plus `INTERNAL_TOKEN`). The gateway exits at startup if one is missing.
- **Register / Revoke**: `lib/chain/cmd/chainctl register-delegation | revoke-delegation`, with the
  same `ME_*` chain variables plus `ME_DELEGATIONS_CONTRACT` and `ME_ADMIN_KEY_HEX`. **Run it on the
  charity admin's own machine. The admin key must not live in the API server** (nor the gateway or
  any agent); whoever holds it decides what agents may spend. `--help` says so too. The
  token hash and caps come from the API's `POST /v1/delegations` response; the `--agent-address` is
  the address of `ME_AGENT_KEY_HEX`. Mapping an agent's DID to that chain address is by operator
  convention: nothing links them.

The sender of a Pay must equal the delegation's on-chain `agent`; registering that address, and
funding the agent account so it exists and can pay fees, happen out of band.

### Recipient commitment and the payout address

The treasury needs the recipient to be the chain address, since it checks
`recipient_commitment == "sha256:" + hex(sha256(salt || recipient || case_id))`. The API used to
hash the recipient's internal row id. A recipient may now have an optional `payout_address`
(`POST /v1/applications` accepts it, `PUT /v1/applications/{id}/payout-address` sets it before an
approval exists, 409 afterwards). When set, it is the commitment's middle input; when unset the
commitment is unchanged. Only the gateway can read `{recipient, salt}` back, and only while the case
has an address, an issued approval and no sent payout. The web apply form does not collect a payout
address yet; that is a separate UI decision.
