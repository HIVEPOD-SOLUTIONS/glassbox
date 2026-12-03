-- Who drafted a rule, so a different person must publish it (a programme lead could otherwise create and publish a rule
-- alone, and the rule decides how much every case is paid). Null for drafts made before this column existed: they can be
-- published by anyone allowed to, as before.
ALTER TABLE rules ADD COLUMN created_by text REFERENCES staff(id);

-- The payment provider's own reference for a donation (its payment or charge id, or a chain transaction hash). A gift is
-- recorded once per reference, so a webhook the provider delivers twice cannot count the same money twice: the pool and
-- every payout are checked against what donations say arrived. Null for gifts recorded without one (demo mode).
ALTER TABLE donations ADD COLUMN payment_ref text;
CREATE UNIQUE INDEX donations_payment_ref ON donations (charity_id, payment_ref) WHERE payment_ref IS NOT NULL;
