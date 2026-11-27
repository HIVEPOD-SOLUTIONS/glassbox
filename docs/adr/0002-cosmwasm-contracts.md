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
- Writing to the chain: see the addendum below (the Go side now builds and signs the transactions,
  but nothing has been submitted to a real chain).

## Addendum: Go wire format and transaction client

`lib/chain` now builds the contracts' ExecuteMsg JSON (`AnchorMsg`, `RegisterMsg`, `RevokeMsg`,
`PayMsg`) and a hand-written Cosmos transaction client (`chain.Client`: protobuf encoding,
SIGN_MODE_DIRECT secp256k1 signing, account lookup, broadcast, wait for inclusion).
`services/anchor`'s `MEAnchorer.Anchor` uses it. Every chain parameter is configuration
(`ME_REST_URL`, `ME_CHAIN_ID`, `ME_BECH32_PREFIX`, `ME_FEE_DENOM`, `ME_FEE_AMOUNT`, `ME_GAS_LIMIT`,
`ME_ANCHOR_CONTRACT`, `ME_OPERATOR_KEY_HEX`); none has a default.

**Proved (in-process, no chain):**

- The exact bytes Go builds for Anchor, Register, Revoke and Pay are accepted by the real contract
  code under `cw-multi-test`, using the keys and addresses in `lib/testdata/chain-vectors.json`
  (`contracts/treasury/tests/go_chain_vectors.rs`). The Go-signed log checkpoint and rules-key
  approval verify inside the contracts, the recipient commitment and the amount lexeme match, state
  and bank balances are as expected, and flipping a byte of a signature, the signed fields, the salt,
  the recipient or the amount makes the contract reject the message.
- The transaction encoding decodes with the official cosmos-sdk v0.50 / wasmd v0.53 types
  (`lib/chain/interop`, a separate Go module): TxRaw, TxBody, AuthInfo and SignDoc unmarshal and
  re-marshal byte for byte, the Any unpacks to `MsgExecuteContract` with the right fields, the SDK's
  default tx decoder accepts it, the SDK derives the same bech32 address, and the SDK's secp256k1
  verifies the signature over the official SignDoc (and fails over a different chain id or account
  number).
- The anchor service submits through the client to a fake node and reads the event back with `Lookup`.

**Still unproven:**

- Anything against a real chain. The fake node and `cw-multi-test` are not ME Network: real gas
  needs, fee rules, account types, sequence handling under load and error shapes are unknown.
- That ME runs CosmWasm, and its chain id, bech32 prefix, gas denom and fees (all unknown, all
  configuration). The contracts were not built with the CosmWasm optimizer or checked with
  `cosmwasm-check`.
- Key management. `ME_OPERATOR_KEY_HEX` is a raw secp256k1 key in an environment variable; there is
  no HSM/KMS, rotation or separation from the anchor's ed25519 key. The operator account must be
  funded and listed as an anchor operator out of band.
- ~~Pay and Register have no Go caller yet~~ (superseded by the second addendum below). The agent-key
  side of Pay (the sender must be the delegated agent) is untested beyond `cw-multi-test`.

## Addendum 2: payouts, delegations and the recipient address

**Recipient binding.** The treasury recomputes the approval's commitment from the revealed
recipient: `sha256(salt || recipient || case_id)` with `recipient` the chain address. The API used
to put the recipient's internal row id in the middle, which the contract cannot reproduce. A
recipient therefore has an optional `payout_address` (migration `0003_payout_address.sql`). When it
is set the commitment's middle input is that address; when it is not, the commitment is unchanged,
so existing approvals and cases are unaffected. The address is validated at intake
(`^[a-z0-9]{1,83}1[a-z0-9]{6,}$`, at most 128 characters; this checks shape, not that a chain
accepts it) and can be set or changed only until an approval exists: afterwards the commitment in
the signed approval is fixed and a change is refused with 409 (the commitment query locks the
recipient row so the two cannot race). The web apply form does **not** collect a payout address yet;
that is a separate UI decision, so no case created through the web today can be paid on chain.

**Callers.** The gateway's `MEConnector` reads `{recipient, salt}` from `GET
/internal/payouts/chain-recipient` (internal token; 404 unless the case has an address, an issued
approval and no sent payout), checks the commitment locally, builds `PayMsg` from the
gateway-verified approval and delegation id (never from agent arguments), and executes it as the
agent's chain account (`ME_AGENT_KEY_HEX`). The reference it returns is the transaction hash after
inclusion; a rejected, failed or never-included transaction marks the payout failed and returns no
reference, like any connector error. `lib/chain/cmd/chainctl` registers and revokes delegations
from the administrator's machine; the admin key (`ME_ADMIN_KEY_HEX`) is deliberately not part of any
server. `PAYOUT_RAIL=me` with a missing setting stops the gateway at startup.

**Proved (in-process):** the message the gateway submits is byte-identical to `chain.PayMsg`'s
output and the fake node, which fully verifies the signature and encoding, accepts it from the
agent's derived address; `sha256(salt||address||case)` computed from the API's stored values equals
the approval's commitment, which is what the contract checks; the API's 401/404/409 rules; failure
paths give no reference; agent arguments cannot choose recipient, salt, amount, contract, funds or
approval; `chainctl` builds exactly the Register/Revoke messages and never prints the key.

**Not proved:** anything on a real chain (gas, fees, error shapes, whether ME runs CosmWasm). The
Go gateway path and the Rust contract are connected only through the shared message bytes and
formula (`chain-vectors.json`, `go_chain_vectors.rs`), not by running the gateway against the
contract. The mapping from an agent's DID to its chain address is operator convention. Registering
the agent address in the delegations contract and funding it are out of band. If a broadcast
transaction is not seen as included in time, the payout is marked failed although the transaction
might still land; a retry is then stopped on chain by the treasury's one-payout-per-case check,
but the API's record would say failed until reconciled by hand.

## Addendum 3: target VM version (CosmWasm 1.4) and wasm output

**Facts.** The ME Network testnet Hub (chain `mechain_400-1`) reported through its own REST
`node_info` on 2026-11-27: wasmd v0.43.0, wasmvm v1.4.1, cosmos-sdk v0.47.13. wasmvm 1.4 accepts
CosmWasm 1.x contracts (`interface_version_8`) only.

**Decision.** The contracts were written against cosmwasm-std 2.x, which would very likely be
refused at store-code time. They are ported, with behaviour and tests unchanged, to
`cosmwasm-std`/`cosmwasm-schema` `=1.5.11`, `cw-storage-plus` `=1.2.0` and, for tests,
`cw-multi-test` `=0.20.1`. They were first pinned to 1.4.5 to match wasmvm 1.4 exactly, but the real VM
(see Addendum 4) showed that 1.4.5 builds abort on instantiate, so the pin moved to 1.5.11. Go vectors
(`vectors.json`, `chain-vectors.json`) are unchanged and still pass.

**Wasm.** Current stable Rust (1.96) emits bulk-memory operations that cosmwasm-vm 1.4's gatekeeper
rejects (and, since 1.82, reference types and multi-value, which the VM's singlepass compiler does not
take). `contracts/build.sh` therefore builds with Rust 1.81.0 (MVP plus sign-extension, which the VM
allows) and a `-Zbuild-std`/`target-cpu=mvp` nightly mode also works. The `wasm-check` crate asserts
the VM's rules (exports, imports, memory and table limits, forbidden opcodes, size) on the produced
files. No external tool was needed or installed.

**Verified in-process:** the contracts pass all their tests; the artifacts pass the static checks.
**Still requires the live chain:** that the live Hub's configuration matches the versions it reports
(gas and block limits, any extra ante handlers), and that the node versions still hold. **The contracts
have not been uploaded to any public chain.**

### Addendum 4: run on the Hub's real software, in-process

`lib/chain/chainsim` boots wasmd v0.43.0 on cosmos-sdk v0.47.13 with wasmvm v1.4.1 in-process (only
consensus is faked) and drives the contracts through our own deployment tooling. It found, and the
fixes are guarded by tests there:

- **cosmwasm-std 1.4.5 builds abort on every instantiate** under wasmvm 1.4.1
  (`assertion failed: psize <= size + max_overhead`): `release_buffer` reported length as capacity, and
  the allocator in Rust 1.78+ asserts on it. store-code accepted them; only running them showed it.
  cosmwasm-std 1.5.x fixes it, so the workspace is pinned to 1.5.11.
- **Wasm from current stable Rust is rejected by store-code** (`Bulk memory operation detected`),
  proving why `build.sh` uses Rust 1.81.0.
- Chain behaviour our fakes had not shown: REST tx search cannot match event types containing a hyphen
  (so payouts are found by scanning the treasury's executions), a tx below 0.02 umec per gas is refused
  at broadcast, out-of-gas still charges the fee, and the REST gateway needs URL-safe padded base64 for
  smart queries.

Gas used on that chain is in `docs/me-testnet.md`. **Not verified:** the live Hub itself, which no one
has sent a transaction to.

## Addendum 5: admin controls (mechanisms built, values undecided)

The three contracts fixed their keys and lists at instantiate. They now have optional admin controls
(`docs/decisions/treasury-admin.md` has the decisions, what each maps to and the limits):

- **treasury**: pause (admin or a pauser; unpause admin only), delayed rules-key rotation (old-key approvals refused
  from the apply), delayed sweep to a reserve fixed at instantiate, a treasury-wide rolling cap (tightening immediate,
  raising delayed), a rate change bounded in basis points and delayed, two-step admin handover, a `glassbox_admin`
  event for each action, and `Config` / `Paused` / `GlobalSpent` queries. `Pay` also sets a plain `case_id` attribute so the
  REST search `wasm.case_id=<id>` finds the payout transaction (the hyphenated custom event cannot be searched).
- **anchor**: `UpdateOperators` (admin, immediate) and a delayed log-key rotation. **delegations**: `UpdateAdmins`
  (any admin, never empty).

Decisions taken in the design: everything is optional with a serde default and **no `admin` means immutable** (an
existing instance's JSON still instantiates, and a missing admin state reads as "no admin"); the admin is just an
address, so a multisig contract works; `apply`/`execute` steps are open to anyone once due (they add no authority);
pausers, the reserve, the delays and the rate bound are fixed at instantiate, so a compromised admin cannot shorten a
delay or redirect a sweep; at most one pending change of each kind. **The values (admin, pausers, reserve, delays,
caps, rate bound) are not decided: they are for the owner to ratify**, and nothing is deployed.

Not built: a recipient ME ID check on chain (the DID query shape cannot be confirmed without the live chain; an API-side
check is separate), donor refunds (none by decision), mirroring admin events into the public log (the chain event is the
trail), and a `migrate` entry point (the contracts are immutable even if a wasm-level admin is set).

Verified on the in-process chain (wasmvm 1.4.1) through `chainctl`: pause and unpause, a pauser unable to unpause, a
stranger unable to do anything admin, rules-key rotation (a held old-key approval refused after apply, new key accepted,
apply before the delay refused), sweep only after the delay and only to the reserve, a second pending change refused,
the global cap across two delegations and its rolling release, the rate bound, the two-step handover with a typo
address, anchor operator and log-key rotation, a delegations admin update, and `PayCase` finding the payout by
`wasm.case_id`. Gas per operation is in `docs/me-testnet.md` (admin operations cost 118,000 to 147,000, a pay 223,000
to 236,000). **Not verified:** the live Hub.

## Addendum 6: upgrades, changeable settings, the recipient's ME ID on chain, and a multisig

Addendum 5 left four things open: the contracts could not be upgraded, the pausers, reserve and delays were fixed at
instantiate, a recipient ME ID could not be required on chain, and no multisig was known to exist on the Hub.

- **Upgrades.** Anchor, delegations and treasury have `migrate(MigrateMsg {})` with a cw2 check in a small shared crate
  (`contracts/common`): the stored name must be this contract's, a stored version above the code's is refused, nothing else changes yet.
  The CosmWasm migrate admin is the chain admin set at instantiate (until now it migrated nothing); `chainctl migrate` uses it.
  Rejected: carrying `MigrateMsg` fields before any migration needs them (YAGNI), and a semver crate (a three-number parse that
  refuses anything else is smaller and fails closed on pre-release suffixes).
- **Settings.** The treasury gains `UpdatePausers` (immediate: a pauser can only stop payments), `ProposeReserve`/`Apply`/`Cancel`
  (after `sweep_delay_secs`) and `ProposeDelays`/`Apply`/`Cancel`. The delay rule is the load-bearing decision: a change that
  shortens a delay waits the longest of the current delays it shortens, and one that only lengthens waits `delay_secs`, so nothing
  can be made faster than the current delays allow anyone to notice; no delay may exceed 365 days, so a typo or a hostile
  proposal cannot lock the delayed actions for good. Existing behaviour, messages and tests are unchanged; the new instantiate fields
  are optional, and stored admin state that predates the new fields reads as "off".
- **ME ID on chain.** With `require_me_id`, `Pay` queries the Hub's DID module and requires an ACTIVE DID for exactly the recipient at
  KYC level at least `min_kyc`. The request is a stargate query written out as JSON by hand and the response is parsed by a
  hand-written protobuf reader: no new dependency, no `stargate` feature (which would have made every contract in one cargo build
  declare `requires_stargate`, and could not be uploaded to a chain without it though the default policy never asks), and everything
  fails closed. **The encoding is verified against the published proto with the real Go protobuf library; it is not verified against
  the live Hub.** That the Hub whitelists `/metaearth.did.Query/Did` for contracts is a third-party claim; nobody has called it from a
  contract on the live chain. On stock wasmd the real chain answers `Unsupported query type: Stargate queries are disabled` and the
  treasury refuses the payment, as designed. The policy is off by default and is changed only through a delayed proposal.
- **A multisig.** `contracts/multisig` wraps cw-plus `cw3-fixed-multisig` 1.1.2 (the newest release compatible with
  cosmwasm-std 1.5, builds under Rust 1.81.0, passes the same VM checks) and adds only entry points, a duplicate-voter and
  zero-weight check, and its own cw2 name. `deploy.json` gains an optional `multisig` section; `chainctl deploy` instantiates it
  first and makes it the admin of the three contracts. Membership is fixed; a rotation deploys a new multisig and hands each
  contract over. Known limit: the anchor has no admin handover message, and re-pointing a CosmWasm admin needs a
  `WasmMsg::UpdateAdmin` that `chainctl multisig propose` does not build; both are for a future migration.
- **Build.** `strip = true` in the release profile: the artifacts are about 30 % smaller (the new code had pushed the treasury past the
  6,000,000-gas store-code limit the tests used). The wasm checks now require `migrate` on the three contracts and not on the
  multisig, and no `requires_stargate` anywhere.

Verified on the in-process chain (wasmvm 1.4.1) through `chainctl`: migrate of all three (second code id; refused for a non-admin and for
another contract's code; state kept; a payment after), the new treasury messages with the delay rules, a treasury that requires an ME ID
refusing closed, and a 2-of-3 multisig deployed as admin governing pause, rules-key rotation, a sweep, anchor operators and a migration,
with outsiders refused, a missed threshold and an expired proposal unable to execute. Gas is in `docs/me-testnet.md`.
**Not verified: the live Hub**, in particular the DID query from a contract.
