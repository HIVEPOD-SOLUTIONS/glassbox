-- A pending payout whose payment call died is resumed by whoever asks next. lease_at is when the
-- API last handed out that right: only one caller wins per resume window, so two resumers (the
-- payout loop and a manual call, or two gateways) cannot run the same payment at once.
-- pending_at stays the start of the pending episode, which the give-up age is measured from.
ALTER TABLE payouts ADD COLUMN IF NOT EXISTS lease_at timestamptz;
