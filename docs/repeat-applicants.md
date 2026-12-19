# Repeat applicants

A person who was supported recently and applies again is not refused, but a staff member looks at the case before any payment. A second need can be
real; what this stops is the same person being paid again automatically, case after case.

## What counts as the same person

The same **phone number** (written any way: `+254 700-000-000` is `+254700000000`) or the same **payout address**, with an earlier case that was
**approved** within the window. A declined case does not count as support. The phone number is kept for this only as a keyed hash
(`recipients.phone_hash`, `vault.Hash`): it can be matched but not read, and the sealed number is unchanged.

When a new case matches, its decision is held for review (`needs_human`) and the applicant's reason gets one sentence, "A staff member will check
this case before any payment." It does not say what matched. `applications.repeat_of` names the earlier case, and staff see it:

* in the review queue ("Applied again: this person was supported before (case …)"),
* in the case table ("repeat applicant").

A reviewer then does what a reviewer does: approve, or decline. The usual notifications apply, so reviewers can be told a case needs review.

## Setting

* `REPEAT_APPLICANT_DAYS`: how far back an earlier approved case counts. Default 90. `0` turns the check off.

## What this does not do

* A new phone number and a new address is a new person to this check. It narrows repeat claims and does not prove need. For that, require an ME ID
  (`treasury.require_me_id`, `ME_ID_REQUIRED=1`, docs/me-testnet.md), and have staff verify identity with a real check (a call-back, a referral).
* The payout address is read when the decision is made. An address added to a case afterwards is not matched against earlier cases.
* Cases made before this was added have no phone hash, so they do not match.
