# Treasury controls in the dashboard

Staff administrators can change the treasury contract's admin settings from **`/charity/treasury`** instead of `chainctl`:
pause payouts, rotate the rules key, change the delays, the global cap, the payout rate, the reserve address and the ME ID policy,
and manage who may pause. Everyone on staff can read the treasury, its pending changes and the history of requests. This page is
for the person who sets the values in [`decisions/treasury-admin.md`](decisions/treasury-admin.md) (those values are still the
charity's decision: this page only changes how they are entered).

## How a change is made

1. An **administrator** picks an action and fills in its form (each action is described in the page, with what happens on chain).
2. **Safety actions** go out at once: pause, cancel a pending change, tighten the global cap. They can only make the treasury safer
   or undo something that is waiting.
3. **Every other action waits** in the *Requests* list for a **different administrator** to press *Approve and send*. Only then does the
   API sign and send the transaction. A requester can withdraw their own request, anyone with the role can decline it.
4. On chain, the treasury's **own delays apply**: a proposed cap, rate, key, reserve or policy takes effect only after its delay and
   can be cancelled in the meantime. Applying it is a second request (*Apply the pending ...*), approved the same way.
5. The request records who asked, who approved, the exact contract message, the transaction hash, and what the chain answered.

What can be requested is fixed in `lib/chain/admin_actions.go` (the catalog). Nothing outside it can be sent, every parameter is
validated before anything is stored, and the stored message is the exact bytes that are sent. Handing the administrator role to a
new address (`propose-admin` / `accept-admin`) is deliberately **not** in the catalog: do that with `chainctl`.

## What you need

| | |
|---|---|
| A treasury **deployed with an administrator** | `treasury.admin` in `deploy.json` (docs/me-testnet.md, "Optional admin controls"). A treasury deployed without one (the first testnet deployment) cannot be changed by anyone; the page says so. Delays, reserve and the rate limit need it as well. |
| API settings | `ME_TREASURY_CONTRACT` and the usual `ME_REST_URL`, `ME_CHAIN_ID`, `ME_BECH32_PREFIX`, `ME_FEE_DENOM`, `ME_FEE_AMOUNT`, `ME_GAS_LIMIT` |
| The **administrator's key**, held by the API | `ME_TREASURY_ADMIN_KMS_KEY` (production, AWS KMS secp256k1) or `ME_TREASURY_ADMIN_KEY_HEX` (development only). The address of this key must be the treasury's administrator. Without a key the page is read-only. |
| At least **two administrators** | staff with role `admin`. `TREASURY_ALLOW_SELF_APPROVAL=1` lets a lone administrator approve their own request: for development and a one-person charity, and it removes the second pair of eyes. |

Terraform (`infra/terraform/aws`) creates a dedicated `me-treasury-admin` KMS key for this. **It is off by default:** set
`dashboard_treasury_controls = true` to let the API role sign with it (and to get `ME_TREASURY_ADMIN_KMS_KEY` in the `service_env`
output). Turning it on puts the rules key and the treasury admin key in one role, so the two-person rule is enforced by the API
alone; leaving it off, administrators use `chainctl treasury ...` on their own machines (or the multisig) and the dashboard is read-only. It is a different key from `me-admin` (the delegations admin chainsync
uses), so the two roles stay separate. Use that key's address as `treasury.admin` when you deploy.

## What this does and does not protect

The API now holds a key with the treasury's admin rights, so what guards it is in the API, not the web page: the role check, the
second administrator, the catalog, and the contract's delays and limits. A compromised API process could still send anything in the
catalog that the key may send (loosening changes still wait out the on-chain delay, which is the time to notice and cancel). The
passkey sign-in (docs/passkeys.md) makes the two administrators' approvals stronger than a shared token, and a cw3 multisig as the
treasury administrator (docs/me-testnet.md, "A multisig as the admin") removes the single key altogether, at the cost of members
signing each change themselves instead of this page. A request's outcome is in the database and on the chain; the on-chain event
reaches the public log only through `chainsync`'s mirror, which names the transaction, not the staff members.

If the API stops while a request is *Sending*, it stays in that state: look the transaction up on chain, and re-request it if it
never landed. A request shown as *Sent, not confirmed yet* was accepted by the node but not seen in a block in time: it may still land.

### Contract hardening in the next release

These change the treasury contract itself and apply once the live treasury is migrated to this release (the stored state and the
messages stay compatible; the signed approval bytes are unchanged):

- **Pausers can cancel.** The admin or any pauser may send any `Cancel*` message (sweep, reserve, rate, global cap, rules key, delays,
  ME ID policy). A pauser still cannot unpause, propose, apply or change the pausers. If the admin key is compromised, a pauser can
  withdraw what it proposed while the delay runs.
- **A sweep is bound to its reserve.** The pending sweep records the reserve it was proposed under. If the reserve was changed before the
  sweep is executed, `ExecuteSweep` is refused (`SweepReserveChanged`): cancel it and propose again. A sweep proposed before the release has
  no recorded reserve and pays the current one, as before.
- **Instantiate is bounded.** Delays may not exceed one year (as for proposals) and `max_rate_change_bps` may not exceed 10,000 (100%).
  There is still no minimum: delays can be zero, and `ProposeDelays` can shorten them to zero after the current delay, on purpose, for the
  testnet.
- **Spend history is bucketed.** The treasury-wide and per-delegation histories merge payments into hourly entries, with the time rounded
  up to the next hour so a payment leaves the cap window up to an hour later than before, never earlier. This keeps `Pay`'s gas bounded;
  totals and the caps themselves are unchanged. Entries written before the release keep their exact times.

### Delegations ceilings (live on the testnet since 2026-12-04)

Today any single delegations admin can `Register` a delegation with any caps and any expiry. The delegations contract release adds
**ceilings** on what `Register` accepts: a maximum `per_tx_cents`, a maximum `per_period_cents` and a maximum lifetime
(`max_lifetime_secs`, measured from the block that registers it to `expires`). No ceiling is set until the code admin sets one, so
the contract behaves exactly as before after the upgrade alone.

- **Set or raise: only the CosmWasm code admin**, through the delegations `migrate` message (the multisig on the testnet), for example
  `{"max_per_tx_cents":100000,"max_per_period_cents":1000000,"max_lifetime_secs":7776000}` (100000 cents per payment, 1000000 cents per period, 90 days). `{}` still works and changes nothing; a field that is
  present overwrites that ceiling; zero is refused, and so is a per-tx ceiling above the per-period one.
- **Tighten: any delegations admin**, with `TightenCeilings { max_per_tx_cents, max_per_period_cents, max_lifetime_secs }`. Each given
  value must be strictly lower than the current ceiling (or there must be no ceiling yet); raising, equal, zero or an empty message is
  refused. A compromised delegations admin can therefore shrink what can be registered, never widen it.
- `{"ceilings":{}}` reads the ceilings. Existing delegations are never changed or revoked by a ceiling. A delegation that exceeds a
  ceiling is refused at `Register` (`CeilingExceeded` / `LifetimeCeilingExceeded`).

## Trying it without a chain

```
DATABASE_URL=postgres://...@127.0.0.1:5432/emptydb?sslmode=disable scripts/treasury-controls-sim.sh
```

starts `devchain` (a stand-in that models the treasury's admin state; it is **not** the contract) and the local stack with the API
pointed at it and a second administrator added, then prints the addresses. Sign in at `/charity/treasury` as `stf_admin` to
request and `stf_admin2` to approve (access token `dev-staff-token`).

Tested: the catalog against the contract's message builders, and the API's rules (roles, the second approver, immediate actions,
duplicates, concurrent approvals sent once, chain failures) against a database with a fake chain; the page by hand in a browser against
`devchain`; and **against the real testnet treasury** (a deployment with an administrator): a pause from the page, a payout refused
while paused, a resume approved by a second administrator, and the full delay path (propose a higher global cap, an early apply refused
by the contract with `not effective until <time>`, an apply after the delay, then a tightening back). Each request's transaction hash and
the contract's own answer are in the Requests list. Not tested: KMS signing of these transactions, and a browser test suite for the page.

## Who holds the powers, and changing things through a multisig

When the treasury's administrator is a multisig (docs/me-testnet.md, "Admin handover to a multisig"), set `ME_MULTISIG_CONTRACT` on the API.
The treasury page then shows, read from the chain and never from the database:

- **Who holds the powers**: the treasury's own administrator and its **code admin** (the account that may migrate the contract to any
  code, bypassing every delay), each tagged when it is the multisig, plus the contract's code id. A badge says whether both are held by the
  multisig.
- **The multisig**: its threshold ("2 of 3"), its members and their weights, and its recent proposals with their status. An answer the page
  cannot read is shown as "unknown", never invented.
- **Change it through the multisig** (administrators): pick an action and its settings; the server builds the exact message the action
  would send (the same builder and validation as the signing path) and prints the `chainctl multisig propose`, `vote` and `execute`
  commands, each with a Copy button. **Nothing is sent from the page and the server never holds a member's key**: members run the
  commands with their own keys, which is the point of handing the powers to a multisig.

The API serves `GET /v1/treasury/chain` (now with `contract_info`, `admin_is_multisig` and `multisig`) and `POST /v1/treasury/multisig-command`
(admin only; 503 without `ME_MULTISIG_CONTRACT`). The ME ID row also shows the treasury's `allowed_regions`.

## Checking a payment against the chain

On the dashboard, a paid case with a wallet has **Check on chain**. It asks the treasury what it recorded for that case
(`GET /v1/cases/{id}/chain-check`) and compares it with the payout row: "On chain: $2.37 to me1r7ssfwr…7ldhuq. Matches the payout record.", or, never
softened, that the amounts differ or that the treasury has no record. A chain that cannot be asked is an error, not "no payout".
