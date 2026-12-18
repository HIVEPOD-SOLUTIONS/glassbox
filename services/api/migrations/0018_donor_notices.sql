-- Email notices to donors who ask for them: a receipt when a gift is recorded, and a note when a payout draws on their gift. Both are off
-- unless the donor turns them on, and only go to a verified address on the account. A notice is written in the same transaction as the event
-- it reports (a recorded gift, a payout marked sent) and sent afterwards, so a stopped process loses none and a repeat sends none.
ALTER TABLE donors ADD COLUMN notify_receipt boolean NOT NULL DEFAULT false;
ALTER TABLE donors ADD COLUMN notify_used    boolean NOT NULL DEFAULT false;

-- status: pending (to send), sent, failed (given up after a few tries), skipped (the donor turned it off, or removed the address, before it went out)
CREATE TABLE donor_notifications (
  id          text PRIMARY KEY,
  charity_id  text NOT NULL REFERENCES charities(id),
  donor_id    text NOT NULL REFERENCES donors(id),
  kind        text NOT NULL CHECK (kind IN ('receipt','used')),
  donation_id text REFERENCES donations(id),
  payout_id   text REFERENCES payouts(id),
  amount_cents bigint NOT NULL CHECK (amount_cents >= 0),
  status      text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','failed','skipped')),
  attempts    integer NOT NULL DEFAULT 0,
  last_error  text,
  next_at     timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  sent_at     timestamptz
);
-- One receipt per gift, and one "used" note per donor per payout.
CREATE UNIQUE INDEX donor_notifications_once ON donor_notifications (kind, donor_id, COALESCE(payout_id,''), COALESCE(donation_id,''));
CREATE INDEX donor_notifications_pending ON donor_notifications (created_at) WHERE status = 'pending';

ALTER TABLE donor_notifications ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON donor_notifications USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE donor_notifications FORCE ROW LEVEL SECURITY;
