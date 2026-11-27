-- Why a payout failed, in words a person can act on (for example a recipient whose ME ID is no
-- longer active). Null for payouts that did not fail or failed before this column existed.
ALTER TABLE payouts ADD COLUMN failure_reason text;
