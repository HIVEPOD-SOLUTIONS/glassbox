-- When a payout last became "pending": at creation, and again when a failed payout is re-armed.
-- A pending payout whose payment call died (crash, restart, a lost completion) has to be told apart
-- from one that is still in flight, so it can be resumed instead of stuck for ever.
ALTER TABLE payouts ADD COLUMN IF NOT EXISTS pending_at timestamptz NOT NULL DEFAULT now();
