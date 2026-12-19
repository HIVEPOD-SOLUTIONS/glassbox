-- Supporting documents an applicant attaches to their case (docs/evidence.md): a lease, a landlord's letter, a notice, a referral letter. Sealed in the
-- vault like the other personal data, so a copy of the database holds none in the clear. Only staff who review cases can open one, every opening is
-- audited, and nothing here is on the public log. sha256 is of the file as uploaded, so a reviewer can tell if it was swapped.
CREATE TABLE case_evidence (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  application_id text NOT NULL REFERENCES applications(id),
  name           text NOT NULL,
  content_type   text NOT NULL CHECK (content_type IN ('application/pdf','image/png','image/jpeg')),
  size_bytes     integer NOT NULL CHECK (size_bytes > 0),
  sha256         text NOT NULL,
  data_enc       bytea NOT NULL,
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX case_evidence_case ON case_evidence (application_id);

ALTER TABLE case_evidence ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON case_evidence USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE case_evidence FORCE ROW LEVEL SECURITY;
