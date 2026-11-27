-- Asynchronous payout rails (mobile money). One row per provider request for a payout: a payout that
-- the provider failed definitively can be armed again, and each arming is a new attempt with its own
-- provider reference, so a provider never sees one reference twice.
--
-- The row is the persisted state machine: initiated -> pending | failed | unknown -> confirmed | failed.
-- It stores no phone number and no name. Amounts are what the gateway sent, so a callback or status
-- answer that claims a different amount can be recognised.
CREATE TABLE payout_provider_events (
  id                text PRIMARY KEY,
  charity_id        text NOT NULL REFERENCES charities(id),
  payout_id         text NOT NULL REFERENCES payouts(id),
  attempt           integer NOT NULL CHECK (attempt >= 1),
  provider          text NOT NULL,
  wire_ref          text,                 -- the reference we sent the provider (deterministic from payout id and attempt)
  provider_ref      text,                 -- the provider's own id once it has one (receipt, transfer id, financial transaction id)
  state             text NOT NULL CHECK (state IN ('initiated','pending','confirmed','failed','unknown')),
  raw_status        text,                 -- the provider's last status word, truncated
  reason            text,                 -- why it failed, scrubbed of numbers by the gateway
  amount_local_minor bigint NOT NULL CHECK (amount_local_minor > 0),
  currency          text NOT NULL,
  fx_rate           text,                 -- decimal string, local units per 1 USD; null for rails that pay USD
  fx_as_of          text,
  poll_count        integer NOT NULL DEFAULT 0,
  last_polled_at    timestamptz,
  log_index         bigint,               -- the payout.sent record, once appended (so a restart does not append it twice)
  conflict          boolean NOT NULL DEFAULT false, -- the provider contradicted a terminal state: needs a person
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  UNIQUE (payout_id, attempt)
);
CREATE UNIQUE INDEX payout_provider_events_wire ON payout_provider_events (provider, wire_ref) WHERE wire_ref IS NOT NULL;
CREATE INDEX payout_provider_events_open ON payout_provider_events (state) WHERE state IN ('initiated','pending','unknown','confirmed');

ALTER TABLE payout_provider_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON payout_provider_events USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE payout_provider_events FORCE ROW LEVEL SECURITY;
