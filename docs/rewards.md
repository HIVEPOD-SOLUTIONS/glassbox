# Rewards for mirrors and attack reports (planned, not built)

Nothing here exists in the code yet. This page records the intended design so it is not lost.

Both rewards are **bounties**: a fixed amount, paid in MEC, for one confirmed finding. There is no
recurring stipend and no uptime pay. A mirror that runs for a year and finds nothing earns nothing.

| Bounty | Finding | Judged by | Amount |
|---|---|---|---|
| Log equivocation | A mirror or verifier shows two checkpoints, both signed by the log, with the same size and different roots | The verifier, automatically | Highest fixed amount |
| Vulnerability | A real flaw in the services, gateway, agents or contracts | Two admins, after reproducing it | Fixed tiers by severity, paid after the fix ships |

## Rules for both

1. **Separate pool.** Rewards are paid from a reward pool funded by the operator or by gifts labelled for
   it. They are never paid from donations meant for applicants.
2. **Fixed amounts and a hard cap.** The amounts and a monthly cap are published before anyone reports.
3. **One identity, one claim.** A finding pays once, to one ME ID. The first valid reporter wins a duplicate.
4. **Logged.** Every payment writes a signed `reward.paid` record that names the finding and its evidence.
5. **Two-person approval** for vulnerability payments, the same rule as stuck payouts, so no single admin
   can pay a friend. Staff and anyone with insider access cannot claim.

## Vulnerability reports

- Test against a testnet or staging copy only. Real applicants' data and money are out of scope.
- Out of scope: denial of service, social engineering, anything the red-team suite already covers.
- Reports stay private until fixed. Safe-harbour terms are to be written with the policy.

## What a mirror is

A mirror fetches the log's published tiles, checks them, and keeps its own copy of the checkpoints. If the
log ever shows different histories to different people, a mirror's copy is the evidence. The bounty pays
for that evidence; it does not pay for running one.

## Build order when this is picked up

1. Written policy, a private report form and a staff triage list. Pay by hand at first, logged.
2. A way for a mirror or verifier to submit two conflicting checkpoints, checked automatically.
3. Automatic payment of the equivocation bounty, reusing the MEC payout path (`PAYOUT_RAIL=me`).

Open questions: who funds the pool, the amounts, and who the two triaging admins are.
