# Payout integrity

What stops money being recorded as moved when it did not, moved twice, or taken from a pool that does not
hold it. Written after a review of the whole payment path (2026-12-01); each item below was a confirmed
weakness and is now closed in code with tests. What is still open is at the end.

## The pool is in dollars, and only trusted callers fill it
- **Currency.** The pool is counted in USD (`poolCurrency`), in the API's checks and in the web audit
  (`treasuryFromLog`). A donation in another currency is recorded for its donor and adds nothing a dollar
  payout can draw on. Before, 1,000,000,000 KES counted as a billion dollars.
- **Who can record a donation.** `DONATION_MODE` is `verified` by default: only the internal token (a payment
  integration) or an administrator can record one; the public endpoint answers 403. `DONATION_MODE=demo` lets anyone,
  for local development and demos (`scripts/with-stack.sh` and the `.env` examples set it). Wiring a payment
  provider that confirms a gift and then records it is not built; it would call `POST /v1/donations` with the
  internal token.

## One payout at a time per programme, and re-arming checks the pool
Reserving a payout takes a per-programme lock before reading the pool, so two reservations cannot both draw on the
same dollars (it was only taken when a daily cap was set). Re-arming a failed payout checks the pool again: a
failed payout holds no money, so another payout may have taken it.

## A payment is "failed" only when it is known not to have happened
`chain.PayCase` classifies every outcome. Recorded as failed: this transaction was refused at broadcast or failed
in a block (`TxFailedError`), or never left (`NotSentError`), **and** the treasury shows no payout for the case.
Everything else (not included in time, node or network trouble, a cancelled call, the chain not answering) is
`ErrPayUncertain`: the payout stays **pending**. A "failed" row frees the money in the pool, so recording a payment
that landed as failed would let it be paid again.

- A pending payout older than 3 minutes on the chain or simulated rail is **resumed**: the payout loop is offered it
  again and the gateway pays again, which is safe because the chain is asked first and the treasury pays a case
  once. A fresh pending payout is in flight and is refused (409). Mobile-money rails are never resumed by age; they
  are settled by the reconciler against the provider.
- A case paid on chain whose transaction cannot be found by event search is adopted with the reference
  `contract-record:<contract>/<case>`, which anyone can query, instead of being an error that left it unpaid.
- Once money has moved, the `payout.sent` record and the completion survive the caller giving up.
- Mobile rail: if recording the provider request fails, nothing was sent, so the payout is freed instead of left
  pending with no attempt; the failure completion retries.

## The API checks settlement itself
Completing a payout as sent spends the approval and marks the case paid. It is no longer accepted on the caller's
word: a mobile-money payout needs a confirmed provider event; an ME payout needs the treasury contract to show
exactly this payout (set `ME_REST_URL` and `ME_TREASURY_CONTRACT` on the API; the parsing was checked read-only against the
live testnet treasury's real `payout` answer, a payment that has not been re-run through a full live payout since). `PAYOUT_TOKEN` separates the right to
change payout state from the shared internal token.

## M-Pesa
The status callback is the one webhook whose body is believed. Its URL secret is derived from the payout reference
(HMAC under `MPESA_CALLBACK_SECRET`), so a URL seen in a log confirms nothing else, and the shared secret no longer
appears in it. `MPESA_CALLBACK_IPS` is required when `MPESA_ENV=production`.

## Startup refusals
- Dev keys (public, derived from the role name) are refused when a mobile-money provider is in production mode or
  `ME_CHAIN_ID` is the mainnet (`me-chain`).
- A treasury admin key needs `STAFF_AUTH=passkey` unless `GLASSBOX_DEV_KEYS=1`: the second approver must be a
  different person, which the shared staff token cannot tell. `TREASURY_ALLOW_SELF_APPROVAL=1` is development-only.
- A treasury request that waited more than 7 days cannot be approved; ask again.
- `chainctl deploy` refuses an administered treasury with zero `delay_secs` or `sweep_delay_secs` unless
  `treasury.allow_zero_delays` is set.

## Still open (not fixed here)
- **Approvals have no domain separation** (no treasury address or chain id in the signed bytes): a rules key shared
  by two treasuries lets an approval be replayed on the other. The testnet's old treasury shares the new one's rules
  key and delegations contract (10,000,000 umec, no admin). Do not share a rules key across instances in
  production; the real fix changes the signed format.
- **The CosmWasm admin key can migrate a contract to any code**, bypassing every delay: compromising it is total
  loss. Use the multisig as admin.
- **Mobile-money rails have never run against a real provider.** M-Pesa has no automatic resolution of a request that
  timed out (a person resolves it, and there is no staff endpoint for that yet). Flutterwave's reference lookup is
  unconfirmed; a lookup that misses could re-send after the grace period.
- **The API role holds both the rules key and the treasury admin key** in the Terraform; the two-person rule is
  enforced in the API, not by KMS or the chain.
- Smaller: the funding ledger can under-count after some broadcast errors; payout-provider secrets are not in the
  Terraform; sub-cent amounts round differently on the mobile and chain paths.
