-- Resolving a payout the provider never answered (M-Pesa timeouts, a request that may not have been sent) takes
-- two different staff members: one proposes what happened (the money did not move, or it did) with the evidence
-- they found, another approves. Only then does the API mark the payout failed (freeing its approval and pool) or
-- sent. A wrong "failed" can cause a second payment, so no one can do it alone. See payout_resolution.go.
--
-- `event_attempt`, `event_state` and `event_raw` pin the provider request the proposal is about: if its state
-- changes before approval (a late callback, a new attempt), the approval is refused and the proposal must be made again.
-- status:
--   pending    waiting for a second person
--   applied    approved and carried out (`log_index` is the payout.resolution record)
--   rejected   declined, or withdrawn by the person who proposed it
--   expired    nobody approved it in time (the evidence is stale)
CREATE TABLE payout_resolutions (
  id                text PRIMARY KEY,
  charity_id        text NOT NULL REFERENCES charities(id),
  payout_id         text NOT NULL REFERENCES payouts(id),
  event_attempt     integer NOT NULL CHECK (event_attempt >= 1),
  event_state       text NOT NULL,
  event_raw         text NOT NULL DEFAULT '',
  outcome           text NOT NULL CHECK (outcome IN ('failed','sent')),
  checked_with      text NOT NULL CHECK (checked_with IN ('provider_portal','provider_support','bank_statement','recipient_confirmed')),
  evidence_ref      text NOT NULL CHECK (char_length(evidence_ref) BETWEEN 6 AND 120),
  note              text CHECK (char_length(note) <= 500),
  status            text NOT NULL CHECK (status IN ('pending','applied','rejected','expired')),
  requested_by      text NOT NULL REFERENCES staff(id),
  requested_at      timestamptz NOT NULL DEFAULT now(),
  decided_by        text REFERENCES staff(id),
  decided_at        timestamptz,
  log_index         bigint
);
CREATE INDEX payout_resolutions_payout ON payout_resolutions (payout_id, requested_at DESC);
-- One proposal may wait per payout.
CREATE UNIQUE INDEX payout_resolutions_one_pending ON payout_resolutions (payout_id) WHERE status = 'pending';

ALTER TABLE payout_resolutions ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON payout_resolutions USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE payout_resolutions FORCE ROW LEVEL SECURITY;
