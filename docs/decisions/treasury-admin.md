# Decisions: treasury admin controls

The treasury contract (`contracts/treasury`) has **no administrator today**. Its configuration
(`denom`, `rules_pubkey`, `delegations` contract, `units_per_cent`) is fixed when it is
instantiated, anyone may `Deposit`, and the only way funds leave is `Pay`, which needs a valid
delegation, an unexpired approval signed by the rules key, a matching recipient commitment, the
per-payout and rolling-period caps, and a case that was never paid before.

> **Status: the mechanisms are built; the values are not decided.** The owner has not filled in the
> Decision column. Everything below the table ("What is implemented") builds each recommendation as a
> configuration-driven mechanism, with the recommended value written down as the suggested setting. **Every value
> (who the admin is, the multisig's members and threshold, the delays, the pausers, the reserve, the caps, the rate
> bound, whether `Pay` requires an ME ID) is still to be ratified by the owner**; nothing is deployed anywhere, and a
> contract instantiated without an `admin` behaves exactly as before (immutable).
>
> **Addendum 6 (this round):** of the 11 decisions, 1 (a multisig now ships), 2 (`migrate` on all three contracts), 4
> (rules-key rotation, unchanged), 5 (the reserve is now changeable, with the sweep delay), 8 (recipient ME ID, enforced
> on chain, **not verified against the live Hub**) and the settings behind 3 and 11 (the pauser list and the delays
> themselves are now changeable) are implemented. See "What is implemented" and "Addendum 6" below. 6, 7 and 10 were
> already as described there; 9 stays "none".

That is a strong default (a compromised server cannot pay more than the signed limits or pay a case
twice), but it leaves real gaps. Fill in the **Decision** column; once it is complete the controls
can be built, tested and proved against the Go-built messages like the rest.

What exists today as a brake: a charity admin can **revoke a delegation** in the delegations
contract, which stops every payout that delegation could make. That is the only emergency stop.

| # | Question | Why it matters | Recommendation | Decision |
|---|---|---|---|---|
| 1 | **Who holds admin authority?** One address, or a multisig (for example a cw3 multisig of 2-of-3: programme lead, treasurer, an independent trustee)? Should the delegations contract's admin list be the same set? | A single key is a single point of theft or loss. Authority held by a contract needs no one key. | A 2-of-3 multisig for both contracts. Each member's key in KMS or an HSM. | |
| 2 | **Can the contract be changed after deployment (CosmWasm `migrate`)?** Admin = the multisig, or none (immutable)? | Immutable cannot be fixed if a bug is found; changeable can be changed by whoever holds the admin. | Multisig admin through the pilot, then clear the admin after an independent audit. | |
| 3 | **Pause.** May an admin stop `Pay` (not deposits)? Can one admin pause alone, and how many to resume? | Revoking delegations one by one is slow in an emergency. | Any single admin can pause; resuming needs the quorum. | |
| 4 | **Rotating the rules key.** Today a compromised or lost rules key cannot be replaced, and money in the contract would be stranded behind it. Allow an admin to change `rules_pubkey`? With what delay, and do approvals signed by the old key still count? | The rules key authorises every payout. | Admin-only, with a 24 to 48 hour delay and a public event; approvals from the old key are refused from the moment the change takes effect (their lifetime is short anyway). | |
| 5 | **Sweeping funds out.** Should any path let funds leave except `Pay`? To where? | Without one, a retired treasury cannot return what is left. With a free one, an admin key can drain it. | Only to a reserve address fixed at instantiate, with a delay, never to an address chosen at call time. | |
| 6 | **A treasury-wide cap.** Add a cap per 24 hours across all delegations, independent of any one delegation's caps? | Limits the damage if several delegations or the rules key are abused together. | Yes. Lowering it is immediate, raising it has the same delay as item 4. | |
| 7 | **Which asset and at what rate.** `units_per_cent` converts dollars to token units at a fixed rate. If the token is volatile, the dollar value paid drifts. Hold a stablecoin, or the native token with an adjustable rate? | Decides what a recipient actually receives. Already open in `docs/verify-checklist.md` ("ME tokens"). | A stablecoin if the Hub has one. Otherwise an admin-adjustable rate bounded to a small change per day, with delay. | |
| 8 | **Recipient checks.** Should `Pay` require the recipient to hold an ME ID (the Hub exposes the DID module to contracts)? | Ties payouts to identified people on chain as well as in the API. | Yes for the pilot, if the query is reliable on the Hub. Needs confirming against the live chain. | |
| 9 | **Donor refunds.** None, or an admin path to refund a donation? | A mistaken donation is otherwise permanent. | None on chain. Handle by policy and a documented off-chain process. | |
| 10 | **Audit trail.** Should admin actions (pause, key change, rate change) also be written to the public log as signed records? | The log is where people check the charity. | Yes: add a record type for treasury admin actions. | |
| 11 | **Delays and quorum.** What delay and what quorum for each action above? | Too short defeats the delay; too long makes a real emergency impossible. | Pause: immediate. Key and rate changes: 24 to 48 hours. Sweep: 7 days. | |

## The same gap exists in the other two contracts

Found while writing the KMS runbook (`docs/kms.md`): the **anchor** contract fixes its operators and
the log's public key at instantiate, and the **delegations** contract fixes its admin list. Neither has
a way to change them. Rotating the log key, an operator key or an admin key therefore means deploying
a new contract; for the treasury that also means moving funds, which it has no function for.

So decisions 1, 2, 4 and 5 above are not only about the treasury. Whatever you choose for key rotation
and migration should apply to all three contracts, and it is worth deciding **before** the first real
deployment, because the cheapest time to add rotation is before anything is stored on chain.

## Not a decision, but needed first

- Whether a multisig contract exists on the ME Hub is unconfirmed (none is known). `contracts/multisig` is provided so that
  admin authority does not depend on one.
- The admin keys, whichever you choose, should live in KMS (see `docs/kms.md`), never in an
  environment variable.

## What is implemented (treasury, anchor and delegations)

Every control is optional and off unless configured at instantiate (`deploy.json`, see `docs/me-testnet.md`).
With no `admin` the treasury has no authority that can change it. Nothing here has an implicit default: an absent value means
"off" or 0, so no number is deployed unless it is written in `deploy.json`.

| # | Implemented | Suggested configuration (to be ratified) | Not implemented, and why |
|---|---|---|---|
| 1 Who holds admin | `admin` is one address; a multisig **contract** address works because the contract only compares addresses. **A multisig now ships: `contracts/multisig`** (the audited cw-plus `cw3-fixed-multisig` 1.1.2, wrapped; see "The multisig"). `deploy.json` gets an optional `multisig` section (members with weights, threshold, voting period): `chainctl deploy` instantiates it FIRST and uses its address as the CosmWasm migrate admin, the treasury admin and the anchor admin of the three contracts, and as a delegations admin. Tested on the real chain with a 2-of-3. The delegations admin list stays updatable (`UpdateAdmins`, any current admin, never empty). | `multisig`: 3 members, threshold 2, voting period 3 days (placeholders for the owner). Keys in KMS. Leave `delegations.admins` empty to make even delegation registration go through the multisig, or list the day-to-day registrar as well (the default behaviour keeps listed admins alongside the multisig). | Membership, weights, threshold and voting period are fixed when the multisig is instantiated; there is no message to change them (to change them: deploy a new multisig and hand each contract over). The handover exists for the treasury (`ProposeAdmin` / `AcceptAdmin`) and delegations (`UpdateAdmins`); the anchor gained the same two-step handover in version 0.2.0 (an anchor deployed at 0.1.0 is migrated to it first), and the CosmWasm-level admin is re-pointed by `chainctl multisig propose --update-admin-contract` (see `docs/decisions/separating-treasury-control.md`). No multisig is known to exist on the ME Hub, which is why one is provided. |
| 2 `migrate` | **Anchor, delegations and treasury each have a `migrate` entry point** (`MigrateMsg{}`) that checks the cw2 contract name (another contract's state is refused) and refuses downgrades (the same version is allowed), and changes no state yet, so a future version has a defined upgrade path. The CosmWasm-level migrate admin is the chain admin set at instantiate (`deploy.json` top-level `admin`, or the multisig). `chainctl migrate --contract ADDR --code-id N --msg-file F` upgrades programmatically (a multisig does it with `chainctl multisig propose --migrate-contract`). Tested on the real chain: second code id, migrate, refusal by a non-admin, refusal of another contract's code, state kept. | Multisig as the migrate admin through the pilot, then clear the admin after an independent audit (clearing is `WasmMsg::ClearAdmin` through a proposal; not built into chainctl). | Instances created before this version have no cw2 record and cannot be migrated (`cannot migrate: no contract version is stored`); nothing is deployed anywhere, so none exist. The multisig's own code has no migrate and no CosmWasm admin: it is fixed. |
| 3 Pause | `Pause` by the admin or any address in `pausers` (the list is updatable, see the last column); `Unpause` by the admin only. While paused `Pay` fails; `Deposit`, queries, sweeps and admin changes still work. | `pausers`: the on-call operator addresses (single key each); resuming needs the multisig. Pause is immediate. | The admin can always pause. `UpdatePausers{add, remove}` (admin, immediate: a pauser can only stop payments, so changing the list loosens nothing; at most 32; removing a non-pauser is an error) changes the list after instantiate. |
| 4 Rules-key rotation | `ProposeRulesKey` (admin), effective after `delay_secs`; `CancelRulesKey` (admin); `ApplyRulesKey` (anyone, once effective). From the moment it is applied, approvals signed by the old key are refused. One pending change at a time. `glassbox_admin` event on each step. | `delay_secs` = 172800 (48 h). | The delay can now be changed, but only through the delayed `ProposeDelays` (a shortening waits the current longer delay), so it cannot be shortened instantly. |
| 5 Sweep | `ProposeSweep{amount}` (admin), `CancelSweep`, `ExecuteSweep` (anyone, after `sweep_delay_secs`). The destination is the `reserve` fixed at instantiate; no message carries an address. Fails with no reserve or a short balance. | `sweep_delay_secs` = 604800 (7 days); `reserve` = a cold address held separately from the admin. | The reserve can now be changed, but only with `ProposeReserve{address}` / `ApplyReserve` (anyone, once due) / `CancelReserve`, after `sweep_delay_secs`: the destination of a sweep never changes faster than a sweep can be noticed. A pending reserve change does not redirect a sweep before it is applied. A sweep may take the whole balance, also while paused. |
| 6 Treasury-wide cap | `global_cap_cents` over `global_window_secs`, enforced in `Pay` on top of the per-delegation caps. `SetGlobalCap` (admin) is immediate only when it does not loosen the cap; raising goes through `ProposeGlobalCap` / `ApplyGlobalCap` / `CancelGlobalCap` after `delay_secs`. | Window 86400. The cap is the owner's number: a figure no larger than the sum of the delegations the programme can bear to lose in a day (the test fixtures use 120000 cents = $1,200 against two $1,000/day delegations). | See "Limits" for what counts as loosening, and for history when a window is lengthened. |
| 7 Rate | `ProposeRate` (admin), `ApplyRate` (anyone, after `delay_secs`), `CancelRate`; the relative change from the current rate must be within `max_rate_change_bps`, checked at propose **and** at apply. | `max_rate_change_bps` = 500 (5 % per change). | The bound is per change, not per day; see "Limits". Which asset to hold (a stablecoin or the native token) is not a code question and is open. With `max_rate_change_bps` 0 (the default) the rate is fixed. |
| 8 Recipient ME ID | **Built, off by default.** Instantiate options `require_me_id` (default false) and `min_kyc` (0 to 5, default 1). With it on, `Pay` queries the Hub's DID module (`QueryRequest::Stargate`, path `/metaearth.did.Query/Did`, a hand-encoded `QueryDid{address}`), parses the answer with a hand-written protobuf parser and requires `status == ACTIVE`, `kycLevel >= min_kyc` and an `address` equal to the recipient. **Fails closed**: a query error (including "unsupported stargate query" or a path the chain does not whitelist), an empty or unparsable answer, an address mismatch or a missing `DidInfo` refuses the payment. `ProposeMeIdPolicy{require, min_kyc}` / `ApplyMeIdPolicy` / `CancelMeIdPolicy` change it after `delay_secs`. On the in-process chain (stock wasmd, no DID module) a treasury that requires it refuses every payment with `Unsupported query type: Stargate queries are disabled`; without it payments work. | `require_me_id: true`, `min_kyc: 1` for the pilot, **only after** a payment with it on has been tried on the live Hub with a recipient that has an ME ID. | **The encoding is verified against the published proto (Go protobuf runtime, `lib/testdata/chain-vectors.json`), NOT against the live Hub.** That the Hub whitelists `/metaearth.did.Query/Did` for contracts is a claim of a third-party project (leash-id), not something this repository could check, and nobody has called that query from a contract on the live chain. If the Hub rejects it, every payment is refused while the policy is on: pause is not needed, switch the policy off (after `delay_secs`), or never switch it on. An API-side check also exists separately. |
| 9 Donor refunds | None, by decision. | None on chain; handle by policy and an off-chain process. | Deliberately absent: there is no refund message. |
| 10 Admin events to the public log | **Not built.** Every admin action emits a `glassbox_admin` event on chain (`wasm-glassbox_admin`: `action`, `by` and the details, such as `effective_at`), which is the audit trail. | n/a | Mirroring them into the transparency log as a signed record type would need a log schema change and a relay; it is optional because the chain event is already public and immutable. Not built. |
| 11 Delays and quorum | Pause and `UpdatePausers`: immediate. Key, rate, cap-raising, ME ID policy: `delay_secs`. Sweep and reserve change: `sweep_delay_secs`. A change of the delays themselves: the current delay of whatever it shortens (`ProposeDelays`), or `delay_secs` when it only lengthens; no delay may exceed 365 days. Log key: the anchor's `delay_secs`. Admin handover: no delay but two steps. | 0 / 172800 / 604800 seconds as above; anchor `delay_secs` 172800. | The quorum is the multisig's own threshold; the other contracts do not implement one. |

Two-step admin handover: `ProposeAdmin{new_admin}` (admin) then `AcceptAdmin{}` (sent by that address); proposing
again replaces an unaccepted proposal, so a typo is harmless: nobody can accept it and the old admin keeps every power.

### The other two contracts

- **anchor**: `admin`, `delay_secs` at instantiate; `UpdateOperators{add, remove}` (admin, immediate: an operator can only relay checkpoints the log key signed, and the list cannot become empty);
  `ProposeLogKey` / `ApplyLogKey` (anyone, after the delay) / `CancelLogKey`; `Config{}` query; `glassbox_admin` events.
- **delegations**: `UpdateAdmins{add, remove}` by any current admin; the list can never become empty; removing a non-admin is an error (a typo must not pass silently); `Config{}` query; event.

### Limits to know about (honest list)

- **What `SetGlobalCap` accepts immediately:** no cap before (any cap is tighter), or `cap_cents` not above the current cap **and** the same window. A longer window with the same cap is tighter in effect, but the contract only keeps spend history for the current window, so lengthening a window cannot be applied honestly at once and goes through the delay.
- **History when a window is lengthened.** While a longer window is pending, spend history is kept for it. If `delay_secs` is shorter than the extra length, the first part of the new window starts empty (the sums undercount until it fills). Cap tracking also starts only when a cap exists: introducing a cap where there was none starts from zero spend.
- **Rate bound is per change.** Each change is within `max_rate_change_bps`; changes can follow one another every `delay_secs`, so the bound per day is about `max_rate_change_bps` times `86400 / delay_secs`. The recommended 5 % with a 48 h delay is at most 5 % per two days.
- **`apply` and `execute` are open to anyone** once the delay is over. They only complete what the admin proposed, so this adds no authority; it means a lost admin key does not stall a change that is already due.
- **Fixed at instantiate, not changeable later:** `max_rate_change_bps` and the denom, delegations contract and the anchor's admin. Pausers, the reserve, the delays and the ME ID policy can now be changed (see above); everything else changeable goes through a delay.
- **Treasury admin is one address.** Multi-party control is that address being the multisig contract (`contracts/multisig`).
- **An old treasury (instantiated before these controls) has no admin state:** it reads as "no admin", answers no `Config` query, and `chainctl treasury status` says so.
- **Not verified:** the live Hub. Everything above was run on the in-process chain with the Hub's software versions (`lib/chain/chainsim`).

### Suggested deploy.json block (to be ratified)

```json
"treasury": {
  "admin": "me1<2-of-3 multisig address>",
  "pausers": ["me1<on-call operator 1>", "me1<on-call operator 2>"],
  "reserve": "me1<cold reserve address>",
  "delay_secs": 172800,
  "sweep_delay_secs": 604800,
  "global_cap_cents": 500000,
  "global_window_secs": 86400,
  "max_rate_change_bps": 500
},
"anchor": { "admin": "me1<same multisig>", "delay_secs": 172800 }
```

`global_cap_cents` here (500000 = $5,000 a day) is a placeholder for the owner's own figure.

## Addendum 6: upgrades, changeable settings, ME ID on chain, and the multisig

**The multisig (`contracts/multisig`).** The audited cw-plus `cw3-fixed-multisig` 1.1.2 (the newest release compatible with
`cosmwasm-std` 1.5; it builds under Rust 1.81.0 and passes the same VM-rule checks as the other three), used unchanged
through its library interface and wrapped to add entry points, a no-zero-weight and no-duplicate-voter check at instantiate
(the library lets a duplicate through, which would count twice in the total weight), and its own cw2 name and version.
How it works: any member proposes a list of `CosmosMsg`s (a `WasmMsg::Execute` that calls the treasury's `pause`, a
`WasmMsg::Migrate`, ...); the proposer's vote counts as a yes; members vote yes, no, abstain or veto; when the yes weight
reaches the threshold anyone may `Execute` and the contract sends the messages as itself, so the treasury sees the
multisig's address as the admin; a proposal not passed by its expiry can only be closed; one that passed in time can be
executed later (standard cw3). If an inner message fails the whole execution fails and the proposal stays passed, so it
can be retried (for example an `ApplyRulesKey` sent before it is due). Weights, threshold and voting period are fixed at
instantiate; there is no message to change membership.

**What the multisig does and does not govern.** It governs everything that needs the admin address. It does not and need not
govern the open messages: `ApplyRulesKey`, `ApplyRate`, `ApplyGlobalCap`, `ApplyReserve`, `ApplyDelays`,
`ApplyMeIdPolicy`, `ExecuteSweep`, `ApplyLogKey` stay callable by anyone once due (they only complete what the admin proposed),
and a pauser may pause without a vote. A member of the multisig has no authority of their own: calling the treasury directly
is refused (`only the admin may do this`).

**Defaults chosen (all placeholders for the owner).** `min_kyc` = 1; `require_me_id` = false; at most 32 pausers; no delay above
365 days; a delay change that only lengthens waits `delay_secs`; one that shortens waits the longest current delay among the
delays it shortens; the multisig's own code has no CosmWasm admin; with a multisig section `delegations.admins` is the
multisig plus any admins listed.

**Verified, and not.** Verified on the in-process chain (stock wasmd 0.43 / wasmvm 1.4.1, `lib/chain/chainsim`): migrate on all
three contracts, the pausers, reserve, delays and ME ID policy messages, the multisig deployment and every scenario in
`docs/me-testnet.md` section "Operations", and a treasury that requires an ME ID refusing closed (that chain has no DID
module). **Not verified: anything against the live Hub**, in particular that the DID query is reachable by a contract there.
