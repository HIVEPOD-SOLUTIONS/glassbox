-- Covering a donor wallet's network fee when the treasury's asset is not the fee coin (a stablecoin cannot pay a fee). The charity's reserve
-- wallet either grants the donor's wallet a fee allowance (kind 'grant': no funds move, the chain charges the reserve for each fee up to a
-- limit) or sends it a little of the fee coin (kind 'drip'). Every sponsorship is a row, written before anything is sent: it is the audit
-- trail, the per-donor cooldown and the daily cap. A row that is 'sending' or 'needs_review' blocks another for that donor until a person looks.
CREATE TABLE donor_fee_sponsorships (
  id         text PRIMARY KEY,
  charity_id text NOT NULL REFERENCES charities(id),
  donor_id   text NOT NULL REFERENCES donors(id),
  kind       text NOT NULL CHECK (kind IN ('grant','drip')),
  units      numeric NOT NULL CHECK (units > 0),
  status     text NOT NULL CHECK (status IN ('sending','done','failed','needs_review')),
  tx         text NOT NULL DEFAULT '',
  error      text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX donor_fee_sponsorships_donor ON donor_fee_sponsorships (donor_id, created_at DESC);
CREATE INDEX donor_fee_sponsorships_day ON donor_fee_sponsorships (charity_id, created_at);

ALTER TABLE donor_fee_sponsorships ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON donor_fee_sponsorships USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE donor_fee_sponsorships FORCE ROW LEVEL SECURITY;
