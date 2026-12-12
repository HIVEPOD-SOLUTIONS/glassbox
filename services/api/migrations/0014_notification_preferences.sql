-- How an applicant wants to be reached. The email address is sealed in the vault like the phone number
-- (row-bound AES-GCM), so it is never stored in the clear. The phone number is not editable here: mobile-money
-- payouts use it, so only the staff/intake path sets it.
--
-- Existing recipients keep today's behaviour: a text if there is a phone number, no email.
-- Row-level security already covers recipients; new columns need no new policy.
ALTER TABLE recipients ADD COLUMN email_enc    bytea;
ALTER TABLE recipients ADD COLUMN notify_sms   boolean NOT NULL DEFAULT true;
ALTER TABLE recipients ADD COLUMN notify_email boolean NOT NULL DEFAULT false;
