# Deploying Glassbox to the ME Hub testnet

A runbook for the **owner**, with the owner's own funded testnet account.

**Status (2026-12-20): this has been run on the live testnet.** The four contracts (anchor, delegations, stablecoin,
treasury) are deployed on `mechain_400-1` and in use; the addresses and the transactions that show it working are
in the README's [Run records](../README.md#run-records), and the steps that were run are in
[stablecoin-testnet-runbook.md](stablecoin-testnet-runbook.md). The rest of this page was written before that run
and is kept as the reference for the tooling; "What was and was not verified" below says what each test covered.

What a healthy deployment looks like: the Network page reads the chain and the contracts live, and checks each anchor against the chain's own record in your browser.

![The Network page of the live deployment](screenshots/network.png)

What the live run found that the in-process chain did not:

- **Gas.** A payout from a token treasury (the treasury makes a token transfer) used 400,256 gas, just over the 400,000
  limit this page recommends, and the first attempt failed out of gas (`code 11`). A live deployment that pays a token
  should use `ME_GAS_LIMIT=600000` with `ME_FEE_AMOUNT=15000` (the node's minimum gas price is 0.02 umec per gas).
- **Fee grants work.** A donor wallet holding no `umec` gave tUSD to the treasury; the reserve wallet paid the fee.
- **ME ID is per network.** An ME ID created in ME Pass on mainnet is unknown to the testnet's registry, so the testnet
  lookup answers "no ME ID" for it.
- **The testnet node is uneven.** It answers one request and times out the next; reads are retried (`retryRead`).
- **Anchoring runs on chain**: 214 checkpoints anchored so far, each an `anchor` call on the anchor contract.

Still untested live: the contract admin controls. This deployment's treasury was deployed with no admin or pausers, so pause,
sweep, cap changes and the multisig handover were not exercised on it (an earlier deployment did exercise some of them).
So is every item in [verify-checklist.md](verify-checklist.md) that the README run records do not cover.

## Chain facts

Read from the live node's own `node_info` on 2026-11-27 (read-only):

| | |
|---|---|
| chain id | `mechain_400-1` |
| app | `me-hub v2.0.18` (v2.0.20 on 2026-12-18; same SDK, wasmd and wasmvm) |
| cosmos-sdk / CometBFT / wasmd / wasmvm | v0.47.13 / 0.37.5 / v0.43.0 / v1.4.1 |
| bech32 prefix | `me` |
| fee denom | `umec`, 8 decimals (1 MEC = 10^8 umec) |
| minimum gas price | 0.02 umec per gas |
| code upload / instantiate permission | `Everybody` |
| accounts | `/cosmos.auth.v1beta1.BaseAccount`, `/cosmos.crypto.secp256k1.PubKey` |

The faucet (https://www.mec.me/en-US/faucet) and the endpoints (RPC https://beta-hub-26657.explorer-testnet.me,
REST https://beta-hub-1317.explorer-testnet.me) come from third-party project READMEs plus one live read-only
check. **Confirm them yourself** before putting a key anywhere near them. This tooling only uses REST.

Consequences that shaped the code: wasmvm 1.4.1 runs CosmWasm 1.x contracts only, so the contracts are
`cosmwasm-std` 1.5.11 (`interface_version_8`; 1.4.5 builds abort on instantiate, see below); it rejects wasm with bulk-memory instructions, so they are built
with Rust 1.81.0, not current stable.

## Stablecoins

There is no stablecoin on this testnet (checked 2026-12-18): the only token standard in the official docs is MRC20, and the only non-native bank denom is an IBC `urax`.
The treasury can hold an MRC20 token, and `chainctl deploy` can deploy a test one. See `docs/stablecoin.md`.

## Contract binaries: what was verified on the real VM

`contracts/build.sh` builds the four contracts (anchor, delegations, treasury and the optional admin multisig) on `cosmwasm-std` 1.5.11 with Rust 1.81.0 and checks them
against the VM's rules. They were then run in `lib/chain/chainsim`, an in-process chain running the exact Hub
software (wasmd v0.43.0 on cosmos-sdk v0.47.13 with wasmvm v1.4.1): stored, instantiated, and exercised end to
end through this tooling. That is what can be confirmed without the live chain.

Two things only a real VM revealed, both now guarded by tests in `chainsim`:

- `cosmwasm-std` 1.4.5 builds pass store-code but **abort on every instantiate** under wasmvm 1.4.1
  (`assertion failed: psize <= size + max_overhead`). Fixed by 1.5.x.
- Wasm built by current stable Rust (1.96) uses bulk-memory instructions and is **rejected at store-code**
  (`Bulk memory operation detected`). `build.sh` uses 1.81.0 for that reason.

Rebuild before deploying, and compare `contracts/artifacts/checksums.txt` with what `deploy --dry-run` prints.
The release profile now strips the wasm name section (`strip = true`), which made every artifact about 30 % smaller
(anchor 231 KB, delegations 206 KB, treasury 384 KB, multisig 350 KB) and so cheaper to store; the code is the same.
None of the four declares a required capability beyond what wasmd 0.43 offers by default (`iterator`): the treasury's ME ID
query is a stargate query written out as JSON by hand, so the contract uploads to a chain without the `stargate` capability
and only fails closed if it is ever asked to check an ME ID there.

## 1. Accounts and funds

You need one **deployer** account (pays for the six deployment transactions), plus accounts that the deployed
system will use, all funded:

| account | key variable | used by | needs funds for |
|---|---|---|---|
| deployer | `ME_DEPLOYER_KEY_HEX` / `ME_DEPLOYER_KMS_KEY` | `chainctl deploy` | 6 deployment transactions |
| anchor operator | `ME_OPERATOR_*` | anchor service | one anchor tx per checkpoint |
| delegation admin | `ME_ADMIN_*` | `chainctl register-delegation` | a few txs |
| agent | `ME_AGENT_*` | gateway | one tx per payout |
| treasury | (the contract) | holds the payout funds | deposits (`Deposit` message) |

Print an account's address (no network access) and fund it from the faucet:

```
export ME_BECH32_PREFIX=me ME_DEPLOYER_KEY_HEX=<throwaway testnet key, 64 hex>   # see "What not to do"
cd lib && go run ./chain/cmd/chainctl address
```

## 2. deploy.json

```json
{
  "contracts": {
    "anchor":      { "wasm": "contracts/artifacts/glassbox_anchor.wasm",      "sha256": "<from contracts/artifacts/checksums.txt>" },
    "delegations": { "wasm": "contracts/artifacts/glassbox_delegations.wasm", "sha256": "<from contracts/artifacts/checksums.txt>" },
    "treasury":    { "wasm": "contracts/artifacts/glassbox_treasury.wasm",    "sha256": "<from contracts/artifacts/checksums.txt>" }
  },
  "anchor":      { "operators": ["me1<operator address>"], "log_pubkey": "<LOG_SIGNER_DID of the log service, e.g. did:key:z6Mk...>" },
  "delegations": { "admins": ["me1<delegation admin address>"] },
  "treasury":    { "denom": "umec", "rules_pubkey": "<the rules service's did:key, or 64 hex, or base64>", "units_per_cent": "10000" },
  "label_prefix": "glassbox-testnet-1",
  "admin": "me1<address allowed to migrate the contracts, or leave out for immutable contracts>",
  "gas": {
    "store_code":  { "gas_limit": 50000000, "fee": "1000000" },
    "instantiate": { "gas_limit": 800000,  "fee": "16000" }
  }
}
```

- Relative `wasm` paths are relative to the config file. `sha256` (optional, recommended) pins the file; a
  mismatch refuses before any request.
- `log_pubkey` and `rules_pubkey` are ed25519 keys: a `did:key:z...`, 64 hex characters or standard base64 of
  the 32 bytes. They must be the real keys of the log service (`LOG_SIGNER_DID`) and the rules service.
- `units_per_cent` is how many `umec` one US cent pays out. It depends on what you decide MEC is worth;
  testnet tokens have no value, 10000 umec (0.0001 MEC) per cent is only an example.
- Fees: `fee` is in the fee denom and must be at least `ceil(gas_limit * 0.02)`: 50,000,000 gas needs 1,000,000
  umec, 800,000 gas needs 16,000 umec. The preflight refuses anything lower. **The upload limit is set by the chain's
  per-byte transaction cost, not by the wasm's execution.** The ME testnet charges 100 gas per byte
  (`/cosmos/auth/v1beta1/params`, `tx_size_cost_per_byte`; the SDK default is 10), so a 226 KB upload spends 22.6 million
  gas on size alone. The node's own estimates (`--simulate`, 23.4M anchor, 21.4M delegations, 39.8M treasury) fit under
  50,000,000 with room, and the block has no gas cap (`max_gas` is -1). The first real attempt with 8,000,000 was rejected at
  broadcast, before inclusion, with `out of gas in location: txSize` and cost nothing; the preflight now reads the per-byte cost and
  refuses a limit below it. The same `store_code` limit applies to every upload, and a fee is charged in full, not refunded
  down to the gas used.
- Unknown fields are an error. `admin` and the three `label`s end up in the contracts' on-chain metadata.
  (That top-level `admin` is the wasm-level admin that may migrate a contract. Anchor, delegations and treasury each have
  a `migrate` entry point, so it can now upgrade them: see "Upgrading a contract" below. It is not the same as the admin
  controls below, which are set in `treasury` and `anchor`. With a `multisig` section it is set to the multisig's address
  and must be left out.)

### Optional admin controls

All optional; **absent means off**, and a config without them instantiates the contracts exactly as before
(immutable). Nothing has an implicit default. **The values are the owner's to ratify**
(`docs/decisions/treasury-admin.md` has the suggested ones); the numbers below are the suggestion, not a decision.

```json
"treasury": {
  "denom": "umec", "rules_pubkey": "...", "units_per_cent": "10000",
  "admin": "me1<admin: an address, or a multisig contract address>",
  "pausers": ["me1<on-call 1>", "me1<on-call 2>"],
  "reserve": "me1<cold reserve>",
  "delay_secs": 172800,
  "sweep_delay_secs": 604800,
  "global_cap_cents": 500000,
  "global_window_secs": 86400,
  "max_rate_change_bps": 500
},
"anchor": { "operators": ["me1..."], "log_pubkey": "...", "admin": "me1<same multisig>", "delay_secs": 172800 }
```

| field | meaning |
|---|---|
| `treasury.admin` | may pause/unpause, propose a rules key, sweep, rate or cap change, and hand the role on |
| `treasury.pausers` | may `Pause` (not `Unpause`); needs `admin` |
| `treasury.reserve` | the only address a sweep can pay; changed later only through `propose-reserve`, after `sweep_delay_secs` |
| `treasury.delay_secs` | wait before a rules-key, rate or cap-raising change can be applied |
| `treasury.sweep_delay_secs` | wait before a sweep can be executed |
| `treasury.allow_zero_delays` | acknowledges deploying an administered treasury with zero delays (then every change takes effect in the block it is proposed, so the delays protect nothing). Without it, `treasury.admin` requires non-zero `delay_secs` and `sweep_delay_secs`. |
| `treasury.global_cap_cents`, `global_window_secs` | total cents payable across all delegations per rolling window (both or neither) |
| `treasury.max_rate_change_bps` | largest relative change of `units_per_cent` per change, in basis points; 0 means the rate is fixed |
| `treasury.require_me_id`, `treasury.min_kyc` | when `require_me_id` is true, `Pay` refuses a recipient without an ACTIVE ME ID at KYC level `min_kyc` (0 to 5; absent = 1) or above, checked on chain. Default false. See "ME ID" below |
| `anchor.admin`, `anchor.delay_secs` | may update operators now and rotate the log key after the delay |

`chainctl` refuses combinations the contract would refuse or that do nothing (pausers without an admin, a cap without
a window, a reserve or delay without an admin, `min_kyc` without `require_me_id`). It cannot check that an address is a multisig or that anyone holds
its key: **a wrong `admin` cannot be corrected after deployment** except by `ProposeAdmin` / `AcceptAdmin` from the
address you gave, so check it twice.


### A multisig as the admin (optional `multisig` section)

No multisig contract is known to exist on the ME Hub, so one is provided (`contracts/multisig`, a wrapper over the audited
cw-plus `cw3-fixed-multisig` 1.1.2). Add it to `deploy.json`:

```json
"contracts": { "...": "...", "multisig": { "wasm": "contracts/artifacts/glassbox_multisig.wasm", "sha256": "<from checksums.txt>" } },
"multisig": {
  "members": [
    { "address": "me1<programme lead>", "weight": 1 },
    { "address": "me1<treasurer>", "weight": 1 },
    { "address": "me1<independent trustee>", "weight": 1 }
  ],
  "threshold": 2,
  "voting_period_secs": 259200
}
```

`chainctl deploy` then uploads and instantiates the multisig FIRST, and uses its address as the CosmWasm migrate admin of
all three contracts, as `treasury.admin` and `anchor.admin`, and as a delegations admin (admins listed in `delegations.admins`
are kept alongside it; leave the list empty to make registering a delegation a multisig decision too). `admin`,
`anchor.admin` and `treasury.admin` must then be absent from the config: they come from the multisig, and `chainctl` refuses
a config that sets both. `threshold` is a total voting weight; members, weights, threshold and voting period are fixed when
the multisig is instantiated and there is no message to change them. The multisig's own code has no CosmWasm admin (it is
fixed). `deployment.json` records it as `contracts.multisig`, `admin`, and `ME_MULTISIG_CONTRACT` in `env`. Members must be
accounts that exist on chain (an address that has never been funded can still vote once it has been, but check each one).
A `threshold` of half the total weight or less is refused (two disjoint groups could each pass proposals) unless
`multisig.allow_low_threshold` is `true`. The membership is fixed and the code is not migratable, so losing enough member keys to
meet the threshold locks the treasury for good (no unpause, no sweep, no migrate); the deployment plan says so.

### ME ID in the app (API and apply page), and ME Pass

Separate from the treasury's own check. With `ME_REST_URL` set, the API serves `GET /v1/me-id/{address}`: the status, KYC level and
region of an address's ME ID, from the Hub's DID query, never the ID number or key. The apply page uses it to say, under the wallet
field, whether the address has an ME ID ("ME ID found: active, level 2, region me_earth"). `ME_ID_REQUIRED=1` additionally refuses
chain payouts to an address without one, as before.

**Checked live against the testnet Hub (2026-12-01, read-only):** an address with an ME ID answers `200` with `status`, `kycLevel`
and `regionId` (`me_earth`, the Hub's region id). An address with none answers **HTTP 500** with
`{"code":2,"message":"codespace did code 111: DID not found"}`, not 404; the API treats exactly that body as "no ME ID" and any other
error as "could not check" (fail closed). The first version of the check would have shown a person with no ME ID as "unavailable".
The hub also refused a connection once during testing; the lookup then says it could not check and accepts nothing.

**ME Pass** is Meta Earth's own wallet and ME ID app. Its public documentation lists no SDK, deep link or sign-in protocol, so there
is no integration beyond a link to it (docs.mec.me names https://www.mec.me/en-US/me-pass as the download) and the standard account
format below. **Wallets made in the browser** (apply page, "Make a wallet here") use that standard: BIP39 phrase, BIP44 path
`m/44'/118'/0'/0/0`, secp256k1, bech32 `me`. The phrase is made in the browser and never sent anywhere. The derivation is pinned to
an independent Go implementation (`lib/chain/wallet_vector_test.go` and `web/src/lib/wallet.test.ts` share vectors). Not checked:
that ME Pass restores the same address from the same phrase.

### ME ID (`treasury.require_me_id`)

With `require_me_id` true, `Pay` asks the Hub's DID module whether the recipient has an ME ID before it sends anything:
`QueryRequest::Stargate` with path `/metaearth.did.Query/Did` and a hand-encoded `QueryDid{address}`; the answer must be
a `DidInfo` for exactly that address with `status` ACTIVE and `kycLevel` at least `min_kyc`. Anything else refuses the payment
(`ME ID check failed: ...`): a query error, including `unsupported stargate query` and a path the chain does not whitelist for
contracts, an empty or unparsable answer, an address mismatch, a missing `DidInfo`, an inactive DID, a level below the minimum.
The policy can be changed after deployment with `propose-me-id-policy` (after `delay_secs`).

**First live run (2026-12-01): the Hub answers the contract's query, in JSON.** The policy was proposed (tx `C960F2F9…`), applied
(`335C2AE5…`) and a $2 payment to an address with an ME ID was sent through the gateway. The treasury refused it on chain
(tx `6CE94C0A…`): `ME ID check failed: unreadable DID answer: unsupported wire type 3`. So the Hub does let a contract make the
query, but wasmd returns a Stargate answer as JSON, and the deployed contract's parser only read protobuf (the first byte, `{`, is
protobuf field 15, wire type 3). No payment was made; the policy was proposed off again (`B3F37D47…`) and applied after the delay.
The source now reads both (`contracts/treasury/src/me_id.rs`, with the Hub's real REST answer as a test vector and a payment
through the policy in `tests/me_id_tests.rs`).

**Second live run, after the upgrade (2026-12-01): it works.** The new wasm (sha256 `d8648b2f…`) was stored as code 61 (tx `7B044EB8…`)
and the treasury migrated 54 -> 61 (`B5A8DC3F…`) with its balance and settings unchanged. With the policy on (`5618982C…` proposed,
`6D43C720…` applied), a $2 payment to an address with an ME ID (level 2) was **paid on chain** (`2902DF77…`, treasury
90,000,000 -> 88,000,000 umec), and a $2 payment to an address with no ME ID was **refused by the contract** (`0F261974…`:
`ME ID check failed: the DID query was refused or failed: codespace: did, code: 111`), the balance unmoved. That refusal says "query
failed" rather than "no ME ID" because the Hub reports a missing DID as a query error (code 111). The policy was then proposed off
again (`428F9349…`) and applied (`68A9C23A…`) after the delay. Not done: leaving it on (the values are testnet values, not ratified).

**Third live run, after a second upgrade (2026-12-01).** The contract now refuses an address the Hub reports as `codespace: did, code: 111`
as "the recipient has no ME ID" instead of a generic failed query. New wasm `14a9e372…` stored as code 62 (`F9B7603E…`), treasury migrated
61 -> 62 (`411D9D3F…`). The policy was proposed on (`C7AF339F…`) and applied (`66A8F1D8…`) and **left on** at `min_kyc` 1 (testnet value, not
ratified; it can be proposed off again, which waits `delay_secs`). Checked live on code 62 with the policy on: a payment to an address with no
ME ID was refused with `ME ID check failed: the recipient has no ME ID` (`82EE766C…`), and a $2 payment to an ME ID holder was paid
(`8D795A9F…`, treasury 88,000,000 -> 86,000,000 umec).

The staff cases table shows each case's wallet state ("ME ID active, level 2, me_earth", "No ME ID", "No wallet") from the API's
`wallet` field, which the API fills from the Hub (concurrently, cached for 60 s). The address itself is never sent to the staff page; a Hub
that cannot be reached shows "ME ID could not be checked", never "No ME ID".

**Sub-accounts (2026-12-01).** An ETH-derived address can be bound to someone's ME ID (`MsgCreateSubAccount`); it has no ME ID of
its own, so the Hub's DID query by address says "DID not found". The Hub's REST has a separate lookup
(`/metaearth/kyc/QuerySubAccountDidResponse?sub_account=`, answer: `address` = the MAIN account, `sub_account` = the one asked about;
"not a sub-account" is HTTP 500 `failed to get DID by sub-account`, both shapes checked live and against the Meta Earth JS SDK's source),
and the API uses it when the main lookup finds nothing: the apply page and the staff table say "linked sub-account". **A positive answer
was not checked live** (no sub-account bound to an ME ID was available). **The contract cannot do the same**: I added the sub-account
query to the treasury (`/metaearth.kyc.Query/SubAccountDid`, code 63) and a live payment showed the Hub refuses it for contracts
(`Unsupported query type: '/metaearth.kyc.Query/SubAccountDid' path is not ...`, tx `63F11EAE…`), so that change was taken out again
(code 64, the final source, same behaviour as 62: checked live, a payment to an address with no ME ID refused with "the recipient has no ME ID" (`072F1D86…`), a $2 payment to an ME ID holder paid (`A7AACA64…`, treasury 86,000,000 -> 84,000,000)). A sub-account is therefore refused for payouts at both layers, with the API telling the
recipient to use their main ME address, instead of being accepted by the API and failing on chain.

**Upgrade to the policy-controls release, and a live payout (2026-12-04).** Both contracts were upgraded through the 2-of-3
multisig (the CosmWasm admin), each pinned by `--code-sha256`, one transaction at a time. Uploads need `--gas-limit 50000000 --fee 1000000`
(100 gas per byte; 6,000,000 is refused by the preflight).

| step | result | tx |
|---|---|---|
| store-code treasury (403,244 B, sha256 `5981f7af…`) | code 68 | `A4088ADE…` |
| store-code delegations (sha256 `f8f9d6ab…`) | code 69 | `279EC0FC…` |
| multisig proposal 3: migrate treasury 66 -> 68 with `{}` | proposed / voted / executed | `674009D3…` / `A38F34C8…` / `D780D1C5…` |
| multisig proposal 4: migrate delegations 53 -> 69 with the ceilings | proposed / voted / executed | `EBE5C4E8…` / `55C27465…` / `D6163F3B…` |

After the treasury migration its `config` query was byte-identical to the one recorded before (admin the multisig, delays 600 and 1800,
`require_me_id` true, `min_kyc` 1) and its balance was unchanged at 77,630,000 umec. The delegations `ceilings` query returns
100000 per tx, 1000000 per period, 7776000 seconds. **Live checks:** a delegation of 200,000 cents per tx was refused by the contract
(`4F4758E8…`: `per_tx_cents 200000 exceeds the ceiling 100000`); the demo's delegation (25,000 per tx) registered (`66A8DADB…`) and a
$40 payout was **paid through the new treasury** (`42EF80A0…`, treasury 77,630,000 -> 37,630,000 umec, recipient credited 40,000,000).
Two earlier attempts the same day paid to the admin address, which has no ME ID, and were refused on chain with
`the recipient has no ME ID`: the policy working, not a fault. The demo's anchor step wrote nothing new (a fresh log is smaller than the
size the anchor already holds, 271); the anchor contract was not changed. The keys of all three multisig members are on one machine,
so this upgrade shows the mechanism, not separation of duties.

**What is and is not verified.** The protobuf encoding and the hand-written parser are checked against bytes produced by the
real Go protobuf runtime from the published definitions (`github.com/openmetaearth/me-hub`, `proto/metaearth/did/query.proto`
and `did.proto`, retrieved 2026-11-27), including the proto3 rule that a zero field is absent on the wire, unknown
fields, truncation and garbage. **The protobuf reading is not what the live Hub sends (see above).** That the Hub whitelists
`/metaearth.did.Query/Did` for contracts was first stated by a third-party project (leash-id); the live run above confirms the Hub
answers it from a contract. On the in-process chain (stock wasmd, no
DID module) a treasury that requires an ME ID refuses every payment with `Unsupported query type: Stargate queries are disabled`
and a treasury that does not require it pays as before. **Before switching it on in a real deployment, deploy with it off, then
propose the policy on a testnet treasury and send one payment to a recipient with an ME ID.** If the Hub refuses the query, every
payment fails while the policy is on; propose the policy off again (it waits `delay_secs`), or deploy without it.

## 3. Commands

Set the environment (all required, no defaults, nothing is guessed):

```
export ME_REST_URL=https://beta-hub-1317.explorer-testnet.me     # confirm it first
export ME_CHAIN_ID=mechain_400-1 ME_BECH32_PREFIX=me ME_FEE_DENOM=umec
export ME_DEPLOYER_KEY_HEX=...        # a throwaway testnet key; production: ME_DEPLOYER_KMS_KEY (docs/kms.md)
```

Then, from `lib/`, in this order. Each command runs the read-only preflight first (chain id equals
`--expect-chain-id` and `ME_CHAIN_ID`, the sender exists, its balance covers all fees, each fee meets the
node's minimum gas price, code upload is allowed) and prints the plan.

```
cd lib
# 1. read-only: preflight + build and sign all six transactions, broadcast nothing
go run ./chain/cmd/chainctl deploy --expect-chain-id mechain_400-1 --config ../deploy.json --dry-run

# 2. optional: ask the node how much gas the three uploads take (nothing is broadcast)
go run ./chain/cmd/chainctl deploy --expect-chain-id mechain_400-1 --config ../deploy.json --simulate

# 3. the real thing: spends testnet funds; the result is written to deployment.json (refuses to overwrite one)
go run ./chain/cmd/chainctl deploy --expect-chain-id mechain_400-1 --config ../deploy.json --yes
```

`scripts/me-testnet.sh dry-run | simulate | deploy --yes` is the same thing as a wrapper: it refuses unless the
variables above, `ME_EXPECT_CHAIN_ID`, `DEPLOY_CONFIG` and a key are set, `deploy` refuses without an explicit
`--yes`, and `ME_CHAIN_ID` must equal `ME_EXPECT_CHAIN_ID` (type the chain id you mean twice).

`deploy` stores and instantiates in order anchor, delegations, treasury (the treasury is instantiated with the
real delegations address). `deployment.json` is rewritten after every transaction, so a failure part-way
still leaves the code ids and addresses created so far on disk. Single steps exist too:

```
chainctl store-code  --expect-chain-id ID --wasm FILE --gas-limit N --fee N --yes
chainctl instantiate --expect-chain-id ID --code-id N --label L --msg-file init.json [--admin ADDR] --gas-limit N --fee N --yes
```

`deployment.json` records chain id, deployer, per contract: code id, address, store and instantiate tx hashes,
wasm sha256 and size, and an `env` block with the three `ME_*_CONTRACT` values.

## 4. Point the services at the deployment

From `deployment.json`'s `env` block, plus the chain settings (same on every service):

| service | variables |
|---|---|
| anchor | `ANCHOR_CHAIN=me`, `ME_REST_URL`, `ME_CHAIN_ID`, `ME_BECH32_PREFIX`, `ME_FEE_DENOM`, `ME_FEE_AMOUNT`, `ME_GAS_LIMIT`, `ME_ANCHOR_CONTRACT`, and the operator key `ME_OPERATOR_KMS_KEY` (dev only: `ME_OPERATOR_KEY_HEX`) |
| gateway | `PAYOUT_RAIL=me`, the same chain settings, `ME_TREASURY_CONTRACT`, the agent key `ME_AGENT_KMS_KEY` (dev only: `ME_AGENT_KEY_HEX`), `INTERNAL_TOKEN` |
| chainctl (admin's machine only) | the chain settings, `ME_DELEGATIONS_CONTRACT` (register/revoke, `delegations ...`), `ME_TREASURY_CONTRACT` (`treasury ...`), `ME_ANCHOR_CONTRACT` (`anchor ...`), `ME_ADMIN_KMS_KEY` (dev only: `ME_ADMIN_KEY_HEX`) |

`ME_FEE_AMOUNT` and `ME_GAS_LIMIT` apply to each anchor, payout and delegation transaction: 400,000 gas with a
fee of **10,000 umec** covers them with room (see the table below). The testnet refuses 8,000 (`fee must greater than or equal 10000umec`), so the node enforces a minimum fee per transaction that its `minimum_gas_price` (0.02, which would make 400,000 gas cost 8,000) does not show: use at least 10,000 for every ordinary transaction (the 16,000 for instantiates and the 1,000,000 for uploads were accepted). The operator and agent accounts must be funded,
and the agent's address is what you register in the delegation:

```
export ME_EXPECT_CHAIN_ID=mechain_400-1     # required by every sending chainctl command; must equal ME_CHAIN_ID and the node's network
chainctl register-delegation --id dlg_1 --agent-address me1<agent> --token-hash sha256:<hex> \
   --per-tx-cents 50000 --per-period-cents 100000 --period-secs 86400 --expires 2027-01-31T00:00:00Z   # prints the plan; add --yes to send
```

### Admin commands

All sign with the admin key (`ME_ADMIN_KMS_KEY`, dev only `ME_ADMIN_KEY_HEX`: the same KMS-or-env rules as
`register-delegation`; setting both is refused) and print the transaction hash once the chain reports it included.
The treasury admin and the delegations admin are separate addresses in a real deployment, so run these with the right
key for the contract. `status` only reads and needs no key. **Every sending command (these, `register-delegation`,
`revoke-delegation`, `migrate`, `multisig propose|vote|execute|close`, `fund`, `feegrant`) prints a plan (chain id, sender,
contract, action) and sends nothing until you add `--yes`** (otherwise `not sent: add --yes`, non-zero). It also requires
`ME_EXPECT_CHAIN_ID` (the chain id you intend, no default; for this testnet `mechain_400-1`) and refuses unless it equals
`ME_CHAIN_ID` and the network the node reports. The examples below omit `--yes` for brevity: add it to send. Look at `status` first.

```
chainctl treasury status                                          # config, pending changes, global spend, balance (JSON)
chainctl treasury pause | unpause
chainctl treasury propose-rules-key --pubkey <did:key | 64 hex | base64>
chainctl treasury cancel-rules-key | apply-rules-key
chainctl treasury propose-sweep --amount <base units>            # pays only the reserve fixed at deploy
chainctl treasury cancel-sweep | execute-sweep
chainctl treasury propose-rate --units-per-cent N ; apply-rate ; cancel-rate
chainctl treasury set-global-cap --cap-cents N --window-secs N     # immediate; refused unless it tightens
chainctl treasury propose-global-cap --cap-cents N --window-secs N ; apply-global-cap ; cancel-global-cap
chainctl treasury propose-admin --new-admin me1... ; accept-admin  # accept-admin is run with the NEW admin's key
chainctl anchor status | update-operators [--add A,B] [--remove C] | propose-log-key --pubkey K | apply-log-key | cancel-log-key
chainctl anchor propose-admin --new-admin me1... ; accept-admin   # anchor 0.2.0 and later; accept-admin is run with the NEW admin's key (through a multisig proposal when the new admin is a multisig)
chainctl delegations status | update-admins [--add A,B] [--remove C]
chainctl treasury update-pausers [--add A,B] [--remove C]         # immediate: a pauser can only stop payments
chainctl treasury propose-reserve --address me1... ; apply-reserve ; cancel-reserve   # after sweep_delay_secs
chainctl treasury propose-delays --delay-secs N --sweep-delay-secs N ; apply-delays ; cancel-delays
chainctl treasury propose-me-id-policy --require true|false --min-kyc 0..5 ; apply-me-id-policy ; cancel-me-id-policy
chainctl migrate --contract ADDR --code-id N --code-sha256 HEX --msg-file migrate.json   # upgrade; the sender must be the CosmWasm admin; HEX pins the code (see "Upgrading a contract")
```

`apply-reserve`, `apply-delays` and `apply-me-id-policy` may be sent by anyone once the delay has passed, like the other `apply-*`.
A delay change that SHORTENS a delay waits the longest current delay it shortens (so the safety delays cannot be made shorter
faster than the current ones allow anyone to react); one that only lengthens waits the current `delay_secs`; none may exceed
365 days. Giving both flags of `propose-delays` is required: repeat the value you do not want to change.

### Multisig commands

Run with a MEMBER's key (`ME_ADMIN_KMS_KEY`, dev only `ME_ADMIN_KEY_HEX`). The contract is `--contract` or
`ME_MULTISIG_CONTRACT`. `status` only reads.

```
chainctl multisig status [--proposal N]                   # threshold, members, recent proposals; or one proposal and its votes
chainctl multisig propose --execute-contract ADDR --msg-file msg.json [--title T] [--description D]   # prints the hash, then proposal_id=N
chainctl multisig propose --migrate-contract ADDR --code-id N --code-sha256 HEX --msg-file migrate.json
chainctl multisig propose --update-admin-contract ADDR --new-admin ADDR --confirm-new-admin ADDR   # hand a contract's CosmWasm admin to a new multisig; IRREVERSIBLE once executed
chainctl multisig vote --proposal N --vote yes|no|abstain|veto   # first prints what the proposal does (its messages; a migrate with the code id and its hash); unreadable proposal = nothing sent
chainctl multisig execute --proposal N                    # anyone, once passed
chainctl multisig close --proposal N                      # anyone, once an unpassed proposal has expired
```

`--update-admin-contract` hands the right to migrate a contract (the CosmWasm admin) from this multisig to another one, as a `WasmMsg::UpdateAdmin`. It is checked
before anything is sent: the new admin must be repeated exactly, must be a contract on the chain (an account nobody controls would make the contract
unmigratable for good), must not be the proposing multisig or the contract itself, and this multisig must be the contract's current admin (else the
proposal would pass a vote and then fail to execute). `vote` and `execute` print who receives the admin and whether it is a contract. Proven on the
real chain (`lib/chain/chainsim`): a second multisig takes the treasury's admin by a 2-of-3 vote, the old multisig's migration is then refused by the
chain, and the new one's succeeds.

`msg.json` is the target contract's ExecuteMsg, for example `{"pause":{}}` (the `chain.*Msg` builders write them; the vectors in
`lib/testdata/chain-vectors.json` show each one). Your own proposal counts as your yes vote.

### Operations

**Emergency: stop payments.** Any `pausers` address, or the admin:

```
ME_TREASURY_CONTRACT=... ME_ADMIN_KMS_KEY=<pauser's key> ME_EXPECT_CHAIN_ID=mechain_400-1 chainctl treasury pause --yes
chainctl treasury status        # "paused": true
```

`Pay` now fails with `payments are paused` for every delegation. Deposits and queries still work, and the admin can
still sweep and rotate while paused. Only the admin can `unpause`. To stop one delegation only, `revoke-delegation`.
If the rules key may be compromised, pause first, then rotate it.

**Rotate the rules key (with the delay).**

1. Generate the new key in the rules service's KMS; get its `did:key`.
2. Admin: `chainctl treasury propose-rules-key --pubkey did:key:...`. `status` shows `pending_rules_key.effective_at`
   (unix seconds, block time plus `delay_secs`). The public `wasm-glassbox_admin` event `propose_rules_key` is the notice.
3. Until it is applied the old key still works. To abandon: `cancel-rules-key` (only one change may be pending).
4. After `effective_at`, anyone: `chainctl treasury apply-rules-key`. **From that block, approvals signed by the old key are
   refused**, so switch the rules service to the new key before applying and let in-flight approvals expire or re-issue them.

The anchor's log key is the same procedure with `chainctl anchor propose-log-key | apply-log-key`. Operator and
delegations-admin changes (`update-operators`, `update-admins`) are immediate. An admin handover is
`propose-admin` then `accept-admin` from the new address (a wrong address can never accept, so the old admin keeps authority).

**Upgrading a contract.** Anchor, delegations and treasury have a `migrate` entry point (`MigrateMsg{}`, empty today): it checks the
contract's recorded name (so the anchor's code cannot be migrated over the treasury's state) and refuses a version lower than
the stored one, and changes no data yet, with one exception: the delegations `migrate` message (live on the testnet since 2026-12-04) can carry
the three registration ceilings (see "Delegations ceilings" in `treasury-controls.md`). All fields are optional, `{}` changes nothing,
and only the code admin (the multisig) can set or raise them:
`echo '{"max_per_tx_cents":100000,"max_per_period_cents":1000000,"max_lifetime_secs":7776000}' > migrate.json` (per tx 100000 cents, per period 1000000 cents, 90 days = 7776000 seconds). A delegations admin can
only lower them afterwards.

A migrate bypasses every on-chain delay, so both migrate commands take a REQUIRED `--code-sha256`: the sha256 of the wasm you mean to
run. Before the plan is printed or anything is signed, chainctl reads the checksum the chain recorded for code id N and refuses if the flag
is missing, is not 64 hex characters, the code id does not exist, or the hash differs (upper or lower case both match). The plan then shows
`code: id N, sha256 ... (matches --code-sha256)`.

1. Build and check the new wasm (`contracts/build.sh`), then `chainctl store-code ... --wasm new.wasm --yes`; note the new `code_id`, and
   the hash: `sha256sum contracts/artifacts/glassbox_treasury.wasm` (`store-code` also prints it as `wasm_sha256`, and `deploy` records it
   in `deployment.json`).
2. With a single-key admin: `echo '{}' > migrate.json; chainctl migrate --contract ME1... --code-id N --code-sha256 HASH --msg-file migrate.json`,
   signed by the CosmWasm admin (the deploy.json top-level `admin`), not by the contract's own admin.
3. With a multisig (the multisig is the CosmWasm admin): `chainctl multisig propose --migrate-contract ME1... --code-id N --code-sha256 HASH --msg-file migrate.json`,
   then members vote and anyone executes. Verify afterwards: `curl $R/cosmwasm/wasm/v1/contract/ME1... | jq .contract_info.code_id`.

**Pause when the multisig is the admin.** A pauser (or any member who is also a pauser) pauses alone, at once:
`chainctl treasury pause`. To pause through the multisig instead: `echo '{"pause":{}}' > pause.json`,
`chainctl multisig propose --execute-contract $ME_TREASURY_CONTRACT --msg-file pause.json`, another member
`chainctl multisig vote --proposal N --vote yes`, anyone `chainctl multisig execute --proposal N`. **Unpausing is admin-only**, so it
always needs the multisig: same steps with `{"unpause":{}}`.

**Rotate a key through the multisig.** Rules key: propose `{"propose_rules_key":{"pubkey":"<base64 of the 32 bytes>"}}`
(`chain.ProposeRulesKeyMsg`) through the multisig; once executed, `treasury status` shows `pending_rules_key`; after `delay_secs` anyone sends
`chainctl treasury apply-rules-key`. The anchor's log key is the same with `propose_log_key` and `chainctl anchor apply-log-key`. Add or
remove an anchor operator: propose `chain.UpdateOperatorsMsg` (immediate once executed). Add or remove a pauser: `{"update_pausers":{"add":["me1..."],"remove":[]}}`.

**Change the reserve.** Propose `{"propose_reserve":{"address":"me1<new reserve>"}}` (admin or through the multisig). The public
`propose_reserve` event is the notice; it applies after `sweep_delay_secs`, when anyone sends `chainctl treasury apply-reserve`; `cancel-reserve`
(admin) abandons it. A sweep proposed meanwhile still pays whichever reserve is current when it is executed.

**Change the delays or the ME ID policy.** `propose-delays` / `propose-me-id-policy [--regions a,b]` as above; check `treasury status` for
`pending_delays` / `pending_me_id_policy` and their `effective_at`.

Fund the treasury with the contract's `Deposit` message (funds in `umec`): the treasury pays only from its own balance.

## 4b. The whole demo on the testnet (payout and anchor on chain)

`scripts/me-live-demo.sh` runs the local stack (log, API, gateway, anchor, Postgres, dev keys) with the gateway and the anchor
pointed at your deployment, so one case is decided by the signed rule, **paid through the treasury contract**, and the log is
**anchored on chain**. It then reads the chain back and compares: the treasury's payout record for the case, the treasury and
recipient balances, and the anchor contract's latest checkpoint.

```
export ME_REST_URL=... ME_CHAIN_ID=mechain_400-1 ME_EXPECT_CHAIN_ID=mechain_400-1
scripts/me-live-demo.sh check                       # read-only: deployment, code hashes, keys, balances, treasury funds
DATABASE_URL=postgres://...@127.0.0.1:5432/emptydb?sslmode=disable scripts/me-live-demo.sh run --yes   # spends testnet funds
```

It needs the three throwaway keys `admin.hex`, `agent.hex`, `operator.hex` in `ME_KEYS_DIR` (default `~/.glassbox-testnet`) and a
deployment made with the **dev** log and rules keys, because the local stack signs with those: the contracts accept only the keys
they were deployed with. `DEMO_OWED` (default 40 US dollars) must fit the treasury: at `units_per_cent` 10000, 40 dollars is
40,000,000 umec. `check` refuses when it does not. `run` registers the seed's payout delegation on chain with the admin key, then
runs `agents/glassbox_agents.demo` with `DEMO_PAYOUT_ADDRESS` set (default: the admin address, so you can watch the balance rise).
It is about three to five transactions at 12,000 umec each. It has not been run by its author; `check` has, read-only, against the
deployment in this document.

## 4c. Click through it in the browser

`scripts/me-live-web.sh` brings up the same stack **plus the website and a payout agent that keeps running**, so you can drive the
flow by hand: donate, apply with a wallet address, approve and verify identity as staff, and watch the payout happen.

```
scripts/me-live-web.sh sim                 # rehearsal: simulated rail, nothing on chain, no funds spent
scripts/me-live-web.sh check               # read-only, as in 4b
DATABASE_URL=postgres://...@127.0.0.1:5432/emptydb?sslmode=disable scripts/me-live-web.sh run --yes   # the chain rail: spends testnet funds
```

It needs Node 18+ on PATH (the web app), Go, curl, jq, and an **empty** Postgres database. Add `--reset-db` to `sim` or `run` to empty
it first: it prints the database and host and makes you type the database name, then drops and recreates the `public` and `drizzle`
schemas. That is irreversible and removes everything in that database, so never point it at one you want to keep. When the stack is
ready it prints the addresses: the site at `http://localhost:3000`, staff at `/charity` (staff id `stf_reviewer`, access token
`dev-staff-token`). It keeps running until Ctrl-C. In `run` mode it first registers the demo's payout delegation on chain, and every
payout is a treasury transaction.

- Apply with income under 300 dollars and at least one month behind, and paste a testnet address in the wallet field. The rule pays
  what you owe up to 250 dollars; with `units_per_cent` 10000 the treasury's 50,000,000 umec covers only **50 dollars**, so ask for at
  most that, or deposit more (`chainctl treasury deposit`). Amounts over 200 dollars also need a staff Approve.
- The payout agent waits (`WAITING`) until staff press "Verify identity", then pays (`PAID ... reference <tx hash>`). A refusal
  (`REFUSED`) is final and is logged by the gateway; failures are retried three times.
- Tested in `sim` mode only: a real browser session (apply, staff approve and verify, payout), an API-driven approve-then-verify run
  against a managed Postgres, and the reset option on a throwaway database. The chain rail has not been run by its author.

## 5. Verify afterwards (read-only)

```
R=$ME_REST_URL
curl -s $R/cosmos/base/tendermint/v1beta1/node_info | jq .default_node_info.network          # mechain_400-1
curl -s $R/cosmwasm/wasm/v1/code/<code_id> | jq -r .code_info.data_hash                       # == wasm_sha256 in deployment.json (upper case)
curl -s $R/cosmwasm/wasm/v1/contract/<address> | jq .contract_info                           # code_id, creator, admin, label
curl -s $R/cosmos/tx/v1beta1/txs/<tx hash> | jq '.tx_response | {code, gas_used, gas_wanted}'  # code 0
curl -s $R/cosmos/bank/v1beta1/balances/<treasury address>
```

A smart query takes the query JSON as **URL-safe base64 with padding** in the path (checked against the real
SDK gateway: unpadded gets 400, the standard alphabet's `/` breaks the route):

```
q=$(printf '%s' '{"latest":{"log_id":"glassbox"}}' | base64 -w0 | tr '+/' '-_')
curl -s $R/cosmwasm/wasm/v1/contract/<anchor address>/smart/$q
q=$(printf '%s' '{"payout":{"case_id":"case_123"}}' | base64 -w0 | tr '+/' '-_')
curl -s $R/cosmwasm/wasm/v1/contract/<treasury address>/smart/$q          # null until paid
```

## 6. Fees and gas

The minimum gas price is 0.02 umec per gas; the fee must be at least `ceil(gas_limit * 0.02)` or the node
refuses the broadcast with `insufficient fees; got: ... required: ...`. A transaction that runs out of gas is
still included (and fails, with the fee spent), so be generous with limits: unused gas is not refunded but is
cheap (400,000 gas at 0.02 would be 8,000 umec, but the testnet's floor is 10,000 umec = 0.0001 MEC).

Gas measured on the in-process chain with wasmd's default gas settings (the Hub's may differ: confirm with
`--simulate` and `SimulateExecute` before trusting these):

| operation | gas used | limit used in the tests |
|---|---|---|
| store-code anchor (225,892 B) | 3,002,088 | 6,000,000 |
| store-code delegations (205,605 B) | 2,728,668 | 6,000,000 |
| store-code treasury (384,411 B) | 5,053,146 | 6,000,000 |
| store-code multisig (350,062 B) | 4,616,298 | 6,000,000 |
| instantiate anchor / delegations / treasury | 166,665 / 157,727 / 181,195 | 800,000 |
| instantiate multisig (2-of-3) | 185,290 | 800,000 |
| register delegation (execute) | 136,385 | 400,000 |
| treasury deposit (execute) | 140,902 | 400,000 |
| anchor checkpoint (execute) | 141,882 | 400,000 |
| treasury pay (ed25519 verify + bank send) | 238,533 | 400,000 |
| treasury pay with the admin controls and a global cap configured | 223,162 to 236,122 | 400,000 |
| instantiate treasury / anchor with the admin configuration | 188,790 / 166,203 | 800,000 |
| treasury pause / unpause | 138,007 / 138,057 | 400,000 |
| treasury propose-rules-key / apply-rules-key / cancel-rules-key | 131,559 / 139,073 / 128,673 | 400,000 |
| treasury propose-sweep / execute-sweep / cancel-sweep | 130,075 / 147,140 / 130,499 | 400,000 |
| treasury set-global-cap / propose-global-cap / apply / cancel | 128,890 / 130,919 / 128,756 / 128,634 | 400,000 |
| treasury propose-rate / apply-rate / cancel-rate | 131,910 / 138,899 / 128,542 | 400,000 |
| treasury propose-admin / accept-admin | 130,263 / 138,382 | 400,000 |
| anchor update-operators (add / remove) | 131,836 / 120,907 | 400,000 |
| anchor propose-log-key / apply-log-key / cancel-log-key | 121,029 / 127,945 / 118,132 | 400,000 |
| delegations update-admins (add / remove) | 119,844 / 118,800 | 400,000 |
| migrate anchor / delegations / treasury (to a second code id) | 133,835 / 133,377 / 135,149 | 400,000 |
| treasury update-pausers (add / remove) | 133,817 / 132,632 | 400,000 |
| treasury propose-reserve / apply-reserve / cancel-reserve | 134,742 / 132,017 / 131,932 | 400,000 |
| treasury propose-delays (shorter / longer) / apply-delays / cancel-delays | 134,159 / 134,220 / 131,901 / 131,822 | 400,000 |
| treasury propose-me-id-policy / apply-me-id-policy / cancel-me-id-policy | 133,615 / 131,885 / 131,838 | 400,000 |
| treasury pay, ME ID not required | 217,253 | 400,000 |
| multisig propose (a treasury message) | 144,154 to 154,625 | 400,000 |
| multisig vote | 150,297 | 400,000 |
| multisig execute (pause / unpause / propose-rules-key / propose-sweep / anchor update-operators / migrate) | 228,612 / 219,163 / 227,424 / 222,930 / 214,537 / 221,998 | 400,000 |
| multisig close | 132,691 | 400,000 |

(The sizes are of the artifacts built by `contracts/build.sh` with the stripped name section.) The chain also refuses code
over 800 KiB. Recommend 1.5x to 2x of these as limits on the first run. To estimate on the live chain without
spending: `--simulate` for the uploads, and for an execute use `chain.Client.SimulateExecute`
(`POST /cosmos/tx/v1beta1/simulate`).

## 7. What not to do

- **Never put a production key in an environment file, shell history, CI variable or container.** `*_KEY_HEX` exists for
  throwaway testnet keys and tests. Production signing keys are AWS KMS `ECC_SECG_P256K1` keys (`*_KMS_KEY`,
  see `docs/kms.md`); the tooling refuses both being set, and refuses `*_KEY_HEX` under `GLASSBOX_KEY_PROVIDER=aws-kms`.
- Do not give the admin or deployer key to the API, gateway or any agent: the admin key decides what agents may spend.
- Do not use a mainnet or a funded production account for this testnet run, and do not reuse a key across chains.
- Do not skip `--dry-run`, and do not set `--expect-chain-id` from the same variable you are checking: type the
  chain id you intend.
- Do not deploy `contracts/artifacts/*.wasm` as they are (section 0).
- Do not re-run `deploy --yes` after a partial failure without reading `deployment.json`: it refuses to overwrite
  the file, resume with `store-code` / `instantiate` for the missing steps.
- Do not treat a tx hash as a payout until the tool says the transaction is included and successful.

## What was and was not verified

Verified (tests in this repository):

- `lib/chain/chainsim` boots wasmd v0.43.0 on cosmos-sdk v0.47.13 (CometBFT 0.37.5 types, wasmvm v1.4.1 with
  its real libwasmvm) with the Hub's chain id, `me` prefix, `umec` and a 0.02 umec minimum gas price, and
  serves the **real SDK gRPC-gateway REST API**. Only consensus is simulated. `chainctl deploy`, the contracts, a delegation,
  an anchor, a deposit and a payout all run through our `Client` against it, including the real ante handler
  (fees, minimum gas price, sequences), the real contract errors, and slow-confirmation recovery.
- The wire encoding of the new messages against the official wasmd v0.53 types (`lib/chain/interop`).

Only the live chain can confirm: that the Hub's wasm gas settings and block gas limit match wasmd's defaults,
that its REST/RPC endpoints are as listed and do not rate-limit or prune, that its `store_code` / `instantiate`
event attributes and tx indexer behave as wasmd v0.43.0's, that the `me-hub` fork does not add an ante
decorator, fee market or message filter on top, that the faucet funds a plain `me1...` account, and that
`mechain_400-1`'s `Everybody` upload permission still holds when you run it.

## Findings from running against the real SDK/wasmd code

These contradicted earlier assumptions and are fixed in the tooling (details in the commit notes / tests):

1. The committed wasm does not instantiate (section 0).
2. REST tx search by a contract event is impossible: SDK v0.47's `/cosmos/tx/v1beta1/txs` accepts only
   `^[a-zA-Z_]+\.[a-zA-Z_]+[<>]?=\S+$`, and the treasury's event type is `wasm-glassbox_payout` (hyphen). The
   query value is also unquoted (`type.attr=value`) and `order_by=ORDER_BY_ASC` fails to parse. So `Pay` now also puts
   a plain `case_id` response attribute, which the node records in its `wasm` event, and the payout lookup searches
   `wasm.case_id=<id>` (one indexed request, confirmed on the real gateway) and checks the hit is the treasury's. Only if
   that finds nothing, or the case id has a space/quote the search cannot express, does it fall back to scanning the
   treasury's `execute._contract_address` transactions (capped, with a clear error): that is the path for an instance
   deployed before the attribute existed.
3. Smart-query base64: URL-safe with padding works; unpadded or standard alphabet does not (section 5).
4. A transaction below the minimum gas price is refused at broadcast (code 13, `insufficient fees`), never
   included; an out-of-gas transaction is included and fails with code 11.
5. Admin controls (this round): the in-process chain agreed with every behaviour that was tested: the admin
   transactions, the delays (driven by advancing the chain clock), pause, rotation, sweep, caps, rate and handover
   behaved as in the unit tests, and `wasm.case_id` is searchable through the real REST gateway. Nothing in the
   admin work was contradicted by the chain. The one surprise came from the unit tests (cw-multi-test): CosmWasm
   refuses an event attribute with an **empty value**, so an admin event leaves out an empty list
   (`added`/`removed`) rather than writing it. The in-process chain was not asked to emit one, so that is a rule
   followed, not one the chain was seen to enforce.
6. A CheckTx before the first block runs the ante handler at height 0 (account number 0): an artefact of the
   simulator, not of a real node, noted because it cost a debugging round.
7. Upgrades, settings, ME ID and the multisig (this round). What the real chain showed: (a) wasmd refuses a `MsgMigrateContract` from
   anyone but the CosmWasm admin with `unauthorized`, including the contract's own application-level admin; (b) the contract's own cw2
   name check refuses migrating the treasury onto the anchor's code; (c) **a `QueryRequest::Stargate` reaches the VM fine when sent as
   hand-written JSON, and stock wasmd 0.43 / wasmvm 1.4.1 refuses it with `Unsupported query type: Stargate queries are disabled`**, which
   the treasury turns into a clean refusal of the payment; whether the live Hub answers or whitelists `/metaearth.did.Query/Did` is unknown;
   (d) the contract bytes grew with the new code (treasury 330 KB to 516 KB before stripping), the treasury upload went over the
   old 6,000,000 store-code gas limit, which is why the artifacts are now stripped and the example limit is 8,000,000; (e) cosmwasm-std's `stargate`
   feature would have made every contract in one build declare `requires_stargate` (cargo unifies features across one build), so the
   query is written out as JSON instead and no contract requires it; (f) CosmWasm refuses an event attribute with an empty value, so the
   `update_pausers` event writes `none` for an empty list.

## What the first live `chainsync` run found

`services/chainsync` was run against the testnet (live, with the admin key, a funder key and a funding minimum just above the gateway's
balance), alongside the web stack. It topped the gateway account up once, registered a newly issued money delegation on chain within
about 15 seconds (agent mapped to the gateway's account, dollar caps converted to cents), revoked it within about 10 seconds when
the API revoked it, and mirrored the treasury's real admin events (pause, resume, cap proposal, apply, tightening) into the log as
signed `treasury.admin` records. Two things only the real chain showed:

- **The ME Hub's node wants a tx-search value in single quotes** (`events=execute._contract_address='me1...'`) and answers the bare
  form with `parse error near equal`; vanilla SDK 0.47 wants it bare and refuses the quoted one. `Client.FindTxsByEvent` now tries the
  bare form, falls back to the quoted one on a parse error, and remembers. Before this, the admin-event mirror could not read this chain.
- **A delegation registered with a different expiry than the signed grant is reported, not changed**: `ALERT diverged ... differs from
  the log record in: expires. Nothing was changed.` My live scripts had registered it with a 30-day expiry against the grant's 24 hours;
  they now use the grant's own expiry (`payout.expires_at` in the seed file). Register delegations with exactly what the grant says, or
  let `chainsync` do it.

## What the Meta Earth docs and the `me-hub` source say we can use (read 2026-12-01)

Read from docs.mec.me (26 pages) and the `openmetaearth/me-hub` source on GitHub. The source was read through a summarising
fetch, so field lists and paths are reliable but behaviour descriptions are not verified against the Go. https://api-docs.mechain.io
could not be reached. Where the docs and the live Hub disagreed, the live Hub won (units are 10^8 umec per MEC, not 10^6).

**"ME Earth" is not a product.** The docs use Meta Earth (ME) for the chain and ecosystem. The product list is ME ID, ME Network,
ME Pass and Meta Earth. Nothing about land, maps or a metaverse is documented.

**ME ID**
- Enums: `KycLevel` NONE..FIVE (0 to 5) and `DidStatus` INACTIVE or ACTIVE. No level has a documented meaning. The only use in the Hub
  code is that level TWO or higher pays the inviter a reward, so `min_kyc` is whatever the issuer decided a level means.
- There is no expiry field. Revocation is `kyc.Msg/Remove`, which sets the status to INACTIVE and clears the level and region; the
  treasury already refuses anything but ACTIVE.
- The DID `regionId` is marked unused in the proto, yet the live Hub fills it (`me_earth`). Regions are created on chain by a global
  DAO member, and the id is the lower-cased name. The API's `ME_ID_REGIONS` list can restrict a programme to some regions; the
  contract does not check it.
- Issuing needs an issuer address with an active DID on the KYC service (`kyc.Msg/Approve`). Nothing in the docs lets a charity issue
  IDs itself.

**What a contract may ask the Hub** (`app/keepers/wasm_me_query.go`): exactly `/metaearth.did.Query/Did`, `/metaearth.wstaking.Query/Region`
and `/metaearth.wstaking.Query/FixedDeposit`. DID by ME ID number, every `kyc` query (so sub-accounts) and bank or staking queries are
not allowed. The only custom message is `multi_send` (one tx paying many addresses). There are no custom queries.

**Gas paid by someone else.** The `feegrant` module is implemented and the fee handler uses it, so a grant from a charity account would let
a recipient move funds without holding MEC. A DAO-managed free-gas account list also exists. The docs' "treasury-paid gas for
contracts" is not implemented. For a single contract execute, 40% of the fee goes to the contract's creator.

**ME Pass.** The docs and repos list no SDK, deep link, QR or connect protocol, WalletConnect, Keplr chain suggestion, or sign-in with
ME ID. The wallet signs with Cosmos or Ethermint (EIP-712) keys. A sign-in or wallet connection needs the protocol from Meta Earth
(support@mechain.io appears in their node guides).

**Built from this (2026-12-01):**
- **Regions in the treasury** (code 65). `propose-me-id-policy` takes `--regions a,b`: `Pay` then refuses a recipient whose ME ID belongs to
  any other Hub region (`ME ID check failed: the recipient's ME ID region "x" is not one this treasury pays`). The list is part of the
  delayed policy (same `delay_secs`, applied with `apply-me-id-policy`), at most 16 lower-case ids, and **proposing without `--regions`
  clears the list**. The region comes from the same Hub answer as the status and level; an ID with no region is in no list.
  `treasury status` shows `allowed_regions`. The API's `ME_ID_REGIONS` applies the same rule earlier, when an address is entered.
- **Fee grants** (`chainctl feegrant grant|revoke`, `lib/chain/feegrant.go`). A grant from the funder account lets a recipient's
  transactions be paid from it, up to a limit and until a date, without moving anything now: `--limit N` (at most `FEEGRANT_MAX_UMEC`,
  which must be set) and `--expires-in` (at most 366 days), and nothing is sent without `--yes`. The Hub refuses a second grant to the
  same grantee until the first is revoked. The message bytes are checked against the official feegrant types
  (`lib/chain/interop/feegrant_test.go`). Whether a wallet, ME Pass included, lets its user name a fee granter is not documented.

**Run live on the testnet (2026-12-01).** Code 65 was stored (tx `B434AE04…`, wasm sha256 `4e48c95c…`, 41.4M gas, 900,000 umec fee) and the
treasury migrated to it (`5F4E1754…`); the balance (84,000,000 umec), the policy (`require_me_id`, `min_kyc` 1), the delays and the admin
were unchanged and `allowed_regions` read as empty. Then: a policy listing only `kenya` was proposed and applied after the delay; a $2 payment
to an address whose ME ID is in `me_earth` was **refused on chain** (`C71BD1A9…`: "the recipient's ME ID region "me_earth" is not one this
treasury pays") and the treasury balance did not move. A policy listing `me_earth` was applied and the same $2 payment **succeeded**
(`8048341090…`, 2,000,000 umec to the recipient), which shows the contract reads the real `regionId` from the Hub's JSON answer. The demo
script's own "paid" check then failed (the gateway left the payout pending, the designed answer when it did not see inclusion in time); the
chain shows the payment. The list was then cleared again with a third proposal. A fee grant of 100,000 umec from the deployer to the agent
account was accepted (`2C56F037…`), read back from `/cosmos/feegrant/v1beta1/allowance/...` with the right limit and expiry, and revoked
(`879D3757…`). Not tested: a transaction that actually uses the grant (our client does not set a fee granter, and no wallet's support is documented).

**Approval signing domain, live (2026-12-01).** Code 66 (the contract that signs its own address and the chain id into the approval bytes it
checks; wasm sha256 `e266f900…72d3`, store tx `CC58EBD5…`) replaced code 65 on the live treasury by migration (`98947F32…`); the balance (82,000,000
umec), `require_me_id`, `min_kyc`, delays and admin were unchanged. The API, with `ME_TREASURY_CONTRACT` and `ME_CHAIN_ID` set, signed a $2 approval
for that chain and treasury, and the treasury paid it (`C6830745…`, 2,000,000 umec to the `me_earth` recipient). The demo script's own "paid"
check again reported a failure although the payment is on chain (the gateway left the payout pending). Not run live: an approval for ANOTHER
treasury or chain being refused (it is tested against the contract in `contracts/treasury/src/tests.rs` and the chain simulator). The OLD treasury
(`me1um9dh…`, code 54 era, 10,000,000 umec, no admin) cannot be paid from by this API any more.

**Admin handover to a multisig, live (2026-12-01).** A 2-of-3 multisig (code 67, store tx `38441D99…`, contract
`me1j8ru5a5jg3w92heq2efpstlgejm5krdxvjp02qpp9ceprde7zd8qmuj638`, instantiate `9783E242…`; members the admin, operator and deployer
accounts, weight 1 each, voting period 7 days; it has no CosmWasm admin of its own) now holds:
- the **CosmWasm admin** (the right to migrate to any code) of the anchor, delegations and treasury contracts, handed over with the new
  `chainctl update-admin` (`MsgUpdateAdmin`, checked against wasmd's own types; it refuses an empty new admin, which would make a
  contract immutable, a new admin that is not a contract on the chain, and a `--confirm-new-admin` that differs from `--new-admin`:
  the handover cannot be undone);
- the **treasury's contract admin** (pause, delays, ME ID policy, sweeps), by `treasury propose-admin` and a multisig proposal that
  executed `accept_admin` (proposal 1);
- a seat among the **delegations admins**. The old admin key stays one on purpose: `chainsync` and the demo register delegations
  with it, so removing it would stop payouts. Delegations admins act immediately, so this role is shared, not multisig-only.
The multisig's authority over a contract was proven before the other two were handed over: proposal 2 migrated the anchor (to its
own code, a no-op) by vote and execute, and the anchor's history shows the migration. The treasury kept its 80,000,000 umec and settings.
Consequences: a migration or a treasury admin action now needs two members (`chainctl multisig propose|vote|execute`); the single admin
key can no longer migrate a contract or pause the treasury; and the live web demo's treasury controls (which sign as the admin key) no
longer work against this treasury. **Honest limit:** all three member keys are on one machine, so this is the mechanism, rehearsed and in
force, not yet separation of people. Replace the members with different people's keys (a new multisig and another handover) before
anything that matters depends on it.

**A payment with cents, live (2026-12-01).** Every earlier live payment was a whole number of dollars, which is how a bug that stored decision
amounts as integers went unseen. With that fixed, the chain-rail web stack (on a managed PostgreSQL) took an application for **$2.37**; the rule
approved $2.37, staff verified identity, and the payout agent paid it through the gateway and treasury (tx `D0402D04…`, code 0). The chain
shows exactly `2370000umec` to the recipient, the contract's payout record says `amount_cents: 237`, and the treasury fell from 80,000,000 to
77,630,000 umec (a difference of exactly 2,370,000). The database agrees: decision 2.37, payout `sent` at 2.37 on `me-treasury` with that
reference, and the approval carries `chain_id mechain_400-1` and the treasury address. The testnet Hub is intermittent per connection (some
requests time out while others answer in about a second), so the live scripts now use short timeouts with many retries.

**Not built, on purpose:** `multi_send` batching (it would skip the per-payout replay and cap checks).

## Donations in MEC

A donor can give in MEC instead of a card, and the gift is **recorded from the chain**, not from the donor's word.

1. On `/donate` (shown when the API has `ME_REST_URL` and `ME_TREASURY_CONTRACT`) the donor picks a programme and an amount in dollars. The page
   shows what to send: the amount in the treasury's coin (cents times the contract's `units_per_cent`), the contract address, and the Deposit
   message `{"deposit":{"donation_ref":"web_…","program":"…"}}`, or the equivalent `chainctl treasury deposit` command.
2. The donor sends it from their own wallet. The page holds no key and signs nothing.
3. The donor pastes the transaction hash. `POST /v1/donations/chain {"tx_hash"}` reads the transaction from the node and records a gift only if
   it succeeded, carries exactly one `glassbox_deposit` event **from this treasury contract**, is in the treasury's own denom, and is a whole number
   of US cents. The programme must have a published rule. The payment reference is `me:<hash>`, so one transaction is counted once, and the receipt
   (the tracking link) shows the chain transaction. It needs no staff token: the chain is the proof. Lookups are rate-limited per client.
4. A deposit that is not a whole number of cents, or that holds more than one deposit, is refused with a reason; the coins are still in the treasury, and
   an administrator can record the gift by hand.

Two more ways to give, both ending in the same chain-verified record:

* **Pay from a key pasted into the page** (`web/src/lib/me-wallet.ts`). The donor pastes a recovery phrase or a private key (plain Cosmos keys,
  derivation 118); the page signs the Deposit message in the browser and sends it to the node's REST address (`rest_url` in
  `GET /v1/donations/chain`; the fee and gas come from `ME_FEE_AMOUNT` and `ME_GAS_LIMIT`, default 10,000 umec and 400,000 gas, the testnet's
  minimum fee being 10,000). The key stays in the tab. The transaction bytes are the same as `lib/chain` builds
  (`lib/chain/testdata/deposit_tx_vector.json`).
* **Gift wallets** (below), for a donor with no wallet to sign with.

### Gift wallets (one-time deposit addresses)

Off unless `GIFT_WALLETS=1`. A donor who cannot sign a transaction asks for an address, pays it from any wallet or exchange, and the service moves
the money into the treasury for them.

1. `POST /v1/donations/wallet {"program","amount"}` makes a fresh secp256k1 key, seals it with the vault (AES-256-GCM under a data key that
   KMS wraps, `services/api/vault.go`, the row's id as associated data) and stores `gift_wallets` (migration 0015). It answers with the address and the
   amount to send: the gift in `umec` (cents times `units_per_cent`) plus the deposit's fee. The programme must have a published rule in effect.
   Rate-limited per client; at most 500 gifts may be waiting at once.
2. A watcher in the API (every 10 seconds, one goroutine: **run one API replica**) reads the address's balance. When it holds the gift and the fee
   it sends everything but the fee, in whole cents, into the treasury with the Deposit message `{"donation_ref":"gift_…","program":"…"}`, signed by the
   gift wallet's key. A donor who sends extra gives extra. Under a cent is left behind.
3. It then records the gift from that chain transaction through the same check as a pasted hash (`recordChainDeposit`), so the gift is on the
   public log with the deposit as its reference. `GET /v1/donations/wallet/{id}` (the id is the donor's secret) returns the status, its history and, once
   recorded, the tracking token.
4. Failures are handled in steps: a refused or failed send is retried up to 5 times; a send that may already be pending (the node says the
   transaction already exists), or a wallet whose key cannot be opened, goes to `needs_review` and is **not** retried; a deposit the chain has not
   shown yet is waited for, never sent twice (the wallet sends one transaction in its life, and a node search by sender finds it again).
   An address nobody pays is `expired` after 7 days and its key kept.

What this is, plainly: the server holds the donor's money between their payment and the deposit, and holds the key while it does. Nothing can leave
the address except into this charity's treasury through that one code path, but the key is on the server. So it refuses to turn on outside development
unless the vault key is wrapped by KMS (`GLASSBOX_KEY_PROVIDER=aws-kms`), the key is opened only to sign the deposit and wiped after, and every step
is in `gift_wallet_events`. Back up nothing from the key table to places the vault key is not protected.

Recovering money from `needs_review` or `expired` wallets is by hand: open the row's key with the vault (an operator with the KMS key), and send the
balance back to the donor from a machine you trust. There is no tool for it yet.

Limits: the gift is counted at 1 USD per
`units_per_cent * 100` units, the contract's own rate, with no price feed; the API trusts the node it is configured with (`ME_REST_URL`).
`GET /v1/donations/chain` tells the page whether this is on, and the contract, denom and rate.

