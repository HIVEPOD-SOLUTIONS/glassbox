-- A person who has been supported recently and applies again is not turned away, but a staff member looks at the case before any payment
-- (docs/repeat-applicants.md). "The same person" is the same phone number or the same payout address. The phone is kept only as a keyed hash
-- (vault.Hash), so it can be matched without being readable; the sealed number is unchanged. repeat_of names the earlier case that matched.
ALTER TABLE recipients   ADD COLUMN phone_hash text;
ALTER TABLE applications ADD COLUMN repeat_of  text REFERENCES applications(id);
CREATE INDEX recipients_phone_hash ON recipients (charity_id, phone_hash) WHERE phone_hash IS NOT NULL;
CREATE INDEX recipients_payout_address ON recipients (charity_id, payout_address) WHERE payout_address IS NOT NULL;
