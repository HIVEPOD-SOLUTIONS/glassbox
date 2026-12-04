# Payout integrity

What stops money being recorded as moved when it did not, moved twice, or taken from a pool that does not
hold it. Written after a review of the whole payment path (2026-12-01); each item below was a confirmed
weakness and is now closed in code with tests. What is still open is at the end.

## The pool is in dollars, and only trusted callers fill it
- **Currency.** The pool is counted in USD (`poolCurrency`), in the API's checks and in the web audit
  (`treasuryFromLog`). A donation in another currency is recorded for its donor and adds nothing a dollar
  payout can draw on. Before, 1,000,000,000 KES counted as a billion dollars.
- **Who can record a donation.** `DONATION_MODE` is `verified` by default: only the internal token (a payment
  integration) or an administrator can record one, with the payment's own reference (`payment_ref`, recorded once); with `DONATION_TOKEN`
  set only that token may, not the shared internal token; the public endpoint answers 403. `DONATION_MODE=demo` lets anyone,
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
(HMAC under `MPESA_CALLBACK_SECRET`), so a URL seen in a log confirms nothing else. **The raw `MPESA_CALLBACK_SECRET` now
appears in no URL at all** (third review below): the result and timeout URLs carry their own derived tokens too. Before, they
carried the raw secret, which went to Safaricom in every request and sits in proxy logs, and the status secret was an HMAC
keyed by that same secret, so anyone who had seen one result URL could compute the status URL of any payout and forge the one
callback that is believed. `MPESA_CALLBACK_IPS` is required when `MPESA_ENV=production`.

## Startup refusals
- Dev keys (public, derived from the role name) are refused when a mobile-money provider is in production mode or
  `ME_CHAIN_ID` is the mainnet (`me-chain`).
- A treasury admin key needs `STAFF_AUTH=passkey` unless `GLASSBOX_DEV_KEYS=1`: the second approver must be a
  different person, which the shared staff token cannot tell. `TREASURY_ALLOW_SELF_APPROVAL=1` is development-only.
- A treasury request that waited more than 7 days cannot be approved; ask again.
- `chainctl deploy` refuses an administered treasury with zero `delay_secs` or `sweep_delay_secs` unless
  `treasury.allow_zero_delays` is set.

## Second review (2026-12-01): fixes to the fixes, and more
An adversarial review of the first round's own changes, plus reviews of the other contracts, the arithmetic and
the operational code, found more. Fixed, with tests (each mutation-checked where noted):

- **A refused broadcast is not proof of "not paid".** A second attempt for the same payment, made while the first is
  still waiting in the node, is refused with "already in cache" (SDK code 19) or "sequence mismatch" (32), and the
  mempool-full refusal (20) says nothing either. Those are now uncertain (`TxFailedError.Ambiguous`); only a fee,
  funds or signature refusal, an in-block failure or "never sent" is a definite failure. A payment known to be on
  chain whose transaction search failed, and a chain that cannot be asked before submitting, are uncertain too.
- **Resume has a lease.** Handing a stale pending payout to a resumer resets its resume clock (`lease_at`), so only one
  caller per 3-minute window resumes it (the payout loop and a manual call, or two gateways, no longer run the same
  payment at once). The total pending time is kept (`pending_at`) for the next item.
- **A payout cannot be pending for ever.** After 6 hours pending, a resume whose attempt asked the chain and found no
  payment is ended as failed; if a payment turns up later, re-arming adopts it, and re-arming no longer needs pool
  room when the treasury already shows exactly that payment.
- **The simulated rail is development-only** at reserve (the caller chooses the rail, and it is not checked when
  completed), and completing an ME payout without a way to ask the treasury is refused outside development.
- **An abandoned mobile attempt is replaced.** The wire reference is recorded before the provider is contacted, so an
  attempt with none a minute after it began never reached the provider and is failed.
- **Delegation caps can no longer vanish.** `POST /v1/delegations` with `treasury.pay` and a zero, sub-cent or huge
  `per_tx_usd` used to mint a token with no caps and none of the approval or recipient checks; it is refused, as is
  any treasury tool without caps at the token issuer.
- **Whole-cent validation at every entry** (`lib.WholeCents`): donations, appeal outcomes and caps. `lib.Cents` rounds
  fractions and wraps for huge values and is only for amounts already validated. The period total no longer counts
  the payout being checked, and the lexeme parser no longer wraps.
- **The rule builder wrote a different cap than the one typed** (`toFixed(1)` turned 250.25 into 250.3, a 5-cent
  over-payment on every case); it now writes the exact decimal or refuses.
- **The anchor service could burn its fee every poll.** After a successful on-chain anchor whose log append failed, it
  anchored the same head again each tick (refused in the block, fee charged). The pending record is now logged
  without re-anchoring, a head already anchored is skipped, and failed attempts back off (30 s doubling to 1 h).
- **The funding budget counts an ambiguous broadcast error** (a timeout after the node may have taken the
  transaction) instead of releasing it.
- **Dev stack on the loopback only**; the k8s ingress no longer routes `/internal/*` or the log's signer
  registration; `--reset-db` no longer runs before the `--yes` gate.
- **Tests that prove it:** a seeded random run against the real contract (deposits, payments, replays, tampering)
  checks conservation after every step (mutation-checked: pays one unit too many, replay protection removed, spend not
  recorded all fail it); more Go/Rust amount vectors (0.01 to 499.99); and the failure cases above.

## Third review (2026-12-03): the resolution tool, the gateway and the rest

Six read-only reviewers went through the payout state machine and the new two-person resolution, the gateway, the API's decisions
and auth, the Rust contracts, the chain library and scripts, and the infrastructure. Each finding was checked against the code before
anything was changed. **Fixed, each with a test:**
- **M-Pesa callback secrets** (above): the raw secret is in no URL; each callback kind has its own one-way token.
- **The two-person rule was not enforced under `STAFF_AUTH=token`** (the default) **or `both`**: the shared staff token plus an
  `X-Staff-Id` header names any staff member, so one holder could propose as one and approve as another. Resolving a stuck payout now needs
  a passkey session outside development. The treasury controls already refused to start with an admin key unless `STAFF_AUTH=passkey`.
- **A provider confirming after a payout was called failed** only set a flag; the payout agent could still re-arm and pay again. Re-arming
  and opening a new provider request are refused while any request of the payout is flagged, the payout is listed for a person, and two people
  record what happened (it was paid: marked sent; it was not: the flag is cleared and it may be paid again).
- **A payout can no longer be completed `failed` while its latest provider request is open or confirmed** (the money may have moved).
- **A payout resolved as sent** now carries its amount in the `payout.resolution` record and counts in the public audit of what was paid
  (before it was in the database but not in the ledger's spend figure); the evidence reference typed by a person is stored as
  `staff:<ref>` so it can never be mistaken for another payout's real receipt; the log call is bounded to 10 seconds while locks are held.
- **The delegation's period cap is enforced under the reserve lock** (the gateway read the running total and reserved in separate calls, so
  several payouts for different cases could all pass); `period_secs` of a money token must be an hour to a year.
- **A kill switch that could not be read failed open** (a permission error meant "not paused"); it now stays paused. `simulated-async`
  confirms any reference as paid: it is refused outside development, in the gateway and the API. `PAYOUT_NOTFOUND_GRACE_SECONDS` has a
  floor of 120 seconds, and an FX rate dated in the future (which would never go stale) is refused.
- **`DONATION_MODE=demo` is refused outside development** (it only logged a warning), and **`PAYOUT_TOKEN` is required outside development**
  (the shared internal token is held by eight roles; with it alone a leak could mark a payout sent, fake a provider confirmation or record
  a donation). It is in the Terraform (`payout-token`, the API and gateway roles only). The log, the anchor and chainsync refuse an empty
  `INTERNAL_TOKEN` outside development.
- **One administrator could become another** by minting that person's passkey enrollment link and registering their own authenticator
  under that staff id. An administrator who already has a passkey can now only add another for themselves.
- **Chain tools:** raw hex chain keys and `GLASSBOX_<ROLE>_KEY` seeds are refused when `ME_CHAIN_ID` is the mainnet (use KMS);
  `chainctl update-admin` (irreversible) needs the new admin to be a contract and `--confirm-new-admin`; a multisig whose threshold is half
  the weight or less is refused unless acknowledged, and the plan warns that its membership is fixed; the live scripts refuse the mainnet
  and `--reset-db` refuses a non-local database.
- **Repo and deployment hygiene:** a 14 MB built binary and `glassbox.env` are no longer tracked, `.gitignore` covers `*.env`, `*.hex`,
  `*.tfvars` and the built binaries; docker-compose publishes ports on `127.0.0.1` only; the KMS wrap keys (the charity root seed and the vault
  key) deny `kms:Decrypt` to every principal but the API role; the staff proxy rejects path segments with `/`, `\`, `%`, `?`, `#` or control
  characters; the production manifest sets `STAFF_AUTH=passkey`.

**Then fixed, after a decision, each with tests:**
- **A reviewer could resolve an appeal alone, overturning a denial for any amount.** A rule now carries `max_award_usd`, the most it may
  award to one case (the engine caps every award at it; a rule published from now on must set it, and the rule builder sets it to the maximum
  award). An overturn above it is refused, and an overturn above the rule's review threshold is not approved on one person's word: the decision
  goes to the review queue and a *different* staff member must approve it (both with passkey sessions outside development) before an approval
  is issued. An overturn at or under the threshold works as before.
- **A programme lead could create and publish a rule alone.** The drafter is recorded (`rules.created_by`) and a different person must publish
  it (the publisher already signs with their own key). Outside development both steps need passkey sessions.
- **The donation endpoint had no payment reference and trusted any holder of the internal token.** Outside demo mode every gift needs
  `payment_ref` (the provider's own payment id, or a chain transaction hash) and is recorded once per reference: a webhook delivered twice,
  even at the same moment, returns the gift already recorded (HTTP 200, `duplicate: true`) and counts nothing new; the same reference with a
  different amount is refused. With `DONATION_TOKEN` set (the Terraform `donation-token` secret), only that bearer, not the shared internal
  token, may record a gift; an administrator still can, with a reference.

**Found, not fixed:**
- Contracts, **fixed in the treasury release deployed to the testnet on 2026-12-04 (code 68; a deployment still on an older code keeps the old behaviour until it is migrated)**,
  each with a test: a pauser can now cancel any pending change (sweep, reserve, rate, global cap, rules key, delays, ME ID policy) as well as
  pause, so a compromised admin key is no longer the only party able to stop what it proposed (a pauser still cannot unpause, propose or apply);
  a sweep is bound to the reserve it was proposed under and is refused (`SweepReserveChanged`) if the reserve changed meanwhile (a sweep
  proposed before the release carries no reserve and behaves as before); instantiate refuses a delay above one year and a
  `max_rate_change_bps` above 10,000 (zero delays stay allowed: deliberate, and `ProposeDelays` can still shorten both to zero after waiting);
  and the spend histories (treasury-wide and per delegation) are coalesced into hourly buckets, rounded up so a payment is released from a
  cap later, never earlier, so `Pay` no longer grows with the number of payments. **Remains:** the signed approval names no delegation, so
  an agent can use whichever delegation has the highest caps (binding it is impractical: the approval is signed at decision time, before a
  delegation is chosen); `delegations` still registers caps with no delay, but the release deployed on 2026-12-04 (code 69) bounds what it accepts: ceilings on per-tx cents, per-period cents and delegation lifetime that only the code admin can set or raise (through `migrate`) and a delegations admin can only lower (`TightenCeilings`); until the code admin sets them there are none; the CosmWasm code admin bypasses every delay by design (on the
  testnet it is the multisig; keep it so); and a cw3 proposal that has passed stays executable after it expires, so close stale proposals.
- Infra: **now fixed in the definitions (never applied):** each agent role has its own IAM role that reads only its own token, and the internal token goes only to the intake agent; `infra/k8s/serviceaccounts.yaml` declares the per-service ServiceAccounts and the Deployments use them (see [`deploy-checklist.md`](deploy-checklist.md), which also lists `scripts/check-deploy-config.py`). **Remains:** the Valkey and NATS
  network rules allow the whole VPC CIDR; the MPESA_CALLBACK_IPS allowlist matches the connection address, which behind a proxy is the proxy's.
- Fixed in chainctl: `chainctl migrate` and `multisig propose --migrate-contract` now require `--code-sha256` and refuse unless the chain's recorded checksum for the code id equals it; `multisig vote` and `multisig execute` now read the proposal from the multisig, print its messages (a migrate with its code id and the code's hash) and send nothing if it cannot be read.

## Raw `chainctl` commands are gated (closed)

Formerly "raw `chainctl` commands send immediately". Every `chainctl` command that signs and broadcasts (`register-delegation`,
`revoke-delegation`, `treasury ...` including `deposit`, `anchor ...`, `delegations ...`, `migrate`, `multisig propose|vote|execute|close`,
`fund`, `feegrant`) now goes through one helper (`lib/chain/chainctl/gate.go`, `gateSend`):

- It prints a plan to stderr (chain id, sender address, contract, the action and message) and sends nothing without `--yes`:
  `not sent: add --yes`, a non-zero exit like `deploy`. `feegrant` used to exit zero there and now matches.
- It requires `ME_EXPECT_CHAIN_ID` (no default), checks it equals `ME_CHAIN_ID`, and asks the node (read-only `node_info`) which
  network it is; any difference refuses, with or without `--yes`. This is the same check `deploy` runs (`checkChainID` in `deploy.go`).
- `address` and every `status` command only read and need neither `--yes` nor `ME_EXPECT_CHAIN_ID`.

Tests: `lib/chain/chainctl/gate_test.go` (zero transactions at the fake node without `--yes`; refusal for a missing, differing and
node-mismatched chain id; sends with `--yes`). The live scripts pass `--yes`.

## Still open (not fixed here)
- **Closed: approvals carry a signing domain** (see "Approval signing domain" below).
- **Closed on the testnet: the CosmWasm admin is a 2-of-3 multisig** (see docs/me-testnet.md, "Admin handover to a multisig, live").
  No single key can migrate a contract to other code any more. What remains is who the three members are: they are all keys on one
  machine today, so for real use they must be different people.
- **Mobile-money rails: M-Pesa has run once against the Daraja sandbox** (docs/payout-rails.md, "Verified live"); MTN, Flutterwave and
  Paystack have not. M-Pesa has no automatic resolution of a request that timed out: a person resolves it, and that is now a
  **two-person** staff flow (docs/payout-rails.md, "Resolving a payout the provider never answered"), not a quick endpoint. Flutterwave's lookup by our reference is unconfirmed, so a miss no longer proves that no money moved
  (`NotFoundIsFinal` is false, like M-Pesa): a payout that never reached it stays open for a person instead of being sent again.
- **Closed as a default: the API role no longer holds the treasury admin key unless you opt in** (`dashboard_treasury_controls`,
  default false, in `infra/terraform/aws`). With it on, the rules key and the admin key are in one role and the two-person rule is
  enforced by the API alone, not by KMS or the chain: that is now a deliberate, documented choice, not the default.
- **Closed: a database that holds non-USD donations no longer starts silently.** The pool counts USD gifts only (no FX
  conversion of gifts), so such a database computes a smaller pool than its gifts suggest. The API now refuses to start on
  one (`checkPoolCurrency`, naming the currencies and totals) until the operator sets `ACK_NON_USD_DONATIONS=1`.
- **Closed: the log binds each signer to the record types it may append** (see "Role-to-type binding" below).
- **Single keys on the testnet: handed to the multisig** (CosmWasm admin of all three contracts, the treasury's admin, and a seat
  among the delegations admins). Still true: the delegations admin list also holds the old key, because chainsync registers
  delegations with it and those admins act immediately; and the multisig's three members are keys on one machine.
- **Closed: the ingress no longer reaches `POST /v1/entries`.** The log serves a separate read-only listener (`LOG_PUBLIC_ADDR`,
  `PublicRoutes`: no write handler is registered on it), the `log-public` service points at it, the ingress routes only there, and
  the NetworkPolicy lets the ingress controller reach only that port.
- Closed: payout-provider secrets are in the Terraform (`payout_providers`: secret shells, read by the gateway role only, with the
  `<NAME>_SECRET_ID` variables in `service_env`).
- Closed: the rules engine rounds to the cent by decimal half-up on the amount's shortest decimal form (`lib.RoundCents`, and
  `web/src/lib/round-cents.ts` for the browser preview, tested against the same table), not by the float product `x*100`, which
  turned 1.005 into 1.00. A decision signed before this change keeps its amount; recomputing an old decision in the browser could
  differ by one cent for an amount that sat exactly on a half cent.
- Closed: a Paystack confirmation that carries an amount but no currency is no longer treated as confirmed.

## Role-to-type binding in the log (closed)
Before, the log accepted any record type from any allowed signer, and `INTERNAL_TOKEN` could register a signer, so a
compromised service key or token could put a forged `payout.sent` or `donation.received` in the explorer views.
Now (`services/log/signers.go`, `lib.RoleRecordTypes`, docs/kms.md "Which signers the log accepts"):
- Every allowed signer carries a set of record types (`LOG_ALLOWED_SIGNERS=did=type|type,...`; the dev keys get their
  role's types). An append of another type is refused with 403, nothing is appended, and the refusal is logged.
  api: donation/appeal records; rules: `case.decision`; gateway: `agent.action`, `gateway.block`; payout: `payout.sent`;
  anchor: `checkpoint.anchor`; chainsync: `treasury.admin`; charity root: delegations; staff: `rule.publish`.
- `POST /v1/signers` requires `types`. The internal token can grant only `rule.publish` at runtime, so it can not mint a
  `payout.sent` signer, and it can not widen a signer bound by configuration (409).
- No default of "any type": a bare DID in `LOG_ALLOWED_SIGNERS` stops the service; a bare DID in an old `signers.txt`
  is a signer bound to no types. `*` (any type) exists only as a dev opt-out and is refused unless `GLASSBOX_DEV_KEYS=1`.
- Still true: a holder of a signer's own key can write that signer's types (the key is the authority), and the
  API's public figures still do not read the log.

## Approval signing domain (closed)
An approval used to be valid for any treasury that trusted the rules key (the testnet's old treasury still shares it).
Now the treasury contract reads its own address and the block's chain id from its environment and signs them into the
bytes it checks (`canon::signing_bytes`: `chain_id` and `treasury`, neither may be empty), so an approval made for one
treasury or chain fails with "signature is not valid" on any other, even with the same rules key.
- `lib.Approval` carries `chain_id` and `treasury` (signed, omitted when empty). The API signs them when
  `ME_TREASURY_CONTRACT` is set; `ME_CHAIN_ID` must then be set too (startup error otherwise). With no chain (the simulated
  rail) they are empty, and such an approval is refused on chain.
- `PayCase` refuses an approval with no domain, or for another treasury, before a fee is spent (`ErrApprovalNoDomain`,
  `ErrApprovalOtherDomain`). It still adopts a payment the chain already shows, whatever the approval's format.
- An unused approval issued without the domain is re-signed with it the first time the payout path reads it (same fields,
  same expiry). An approval that expired while a payout for it was in flight (a pending reservation exists) is renewed
  with a new expiry, so the gateway can resume and adopt the chain's record; one that expired with no payout in flight
  stays expired, since that expiry is the control on how long an approval can wait. The amount, recipient commitment and
  decision leaf are never changed.
- Consequence: the testnet's OLD treasury (10,000,000 umec, no admin) can no longer be paid from by this API, because
  its contract does not know the domain and the new approvals sign different bytes. That treasury is abandoned.
- Tests: `contracts/treasury/src/tests.rs` (another treasury or chain is refused), the Go vectors (signed for
  `cosmos-testnet-14002` / `contract2`, asserted by the Rust test), `services/api/approval_domain_test.go`, the chain
  simulator against the real contract.
