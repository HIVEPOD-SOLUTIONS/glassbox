-- Additions the API service needs on top of the spec 6 schema.

ALTER TABLE applications ADD COLUMN program text NOT NULL DEFAULT 'emergency-rent';
ALTER TABLE applications ADD COLUMN access_token_hash text;
ALTER TABLE applications DROP CONSTRAINT applications_status_check;
ALTER TABLE applications ADD CONSTRAINT applications_status_check
  CHECK (status IN ('open', 'facts_pending', 'confirmed', 'decided', 'paid', 'appeal'));

-- One decision per application: evaluation is idempotent.
ALTER TABLE decisions ADD CONSTRAINT decisions_one_per_application UNIQUE (application_id);
ALTER TABLE decisions ADD COLUMN decided_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE decisions ADD COLUMN leaf_hash text;           -- leaf of the log record that authorises the outcome
ALTER TABLE decisions ADD COLUMN reviewed_by text REFERENCES staff(id);
ALTER TABLE decisions ADD COLUMN reviewed_at timestamptz;

ALTER TABLE donations ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();
CREATE UNIQUE INDEX donations_tracking ON donations (tracking_token_hash);

ALTER TABLE appeals ADD COLUMN status text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved'));
ALTER TABLE appeals ADD COLUMN resolved_log_index bigint;

-- Which donation paid for which payout (first in, first out within a programme).
CREATE TABLE allocations (
  id           text PRIMARY KEY,
  charity_id   text NOT NULL REFERENCES charities(id),
  donation_id  text NOT NULL REFERENCES donations(id),
  payout_id    text NOT NULL REFERENCES payouts(id),
  amount       numeric NOT NULL CHECK (amount > 0)
);
CREATE INDEX allocations_donation ON allocations (donation_id);

ALTER TABLE allocations ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON allocations USING (charity_id = current_setting('app.charity_id', true));

-- Apply the isolation policy to the table owner too (superusers still bypass it; run the API as a
-- plain role in production).
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY[
    'staff','rules','donations','recipients','applications','facts','decisions',
    'approvals','delegations','agent_actions','payouts','appeals','allocations'
  ] LOOP
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
  END LOOP;
END $$;
