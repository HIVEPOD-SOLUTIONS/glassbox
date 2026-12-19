-- Proof of need can live in an object store (S3) instead of the database (docs/evidence.md, "Where it is kept"). The file is sealed in the app before it
-- leaves the server either way; here the sealed bytes are the object and the row keeps only where it is. Rows made before this keep their bytes in
-- data_enc, and both kinds work side by side.
ALTER TABLE case_evidence ALTER COLUMN data_enc DROP NOT NULL;
ALTER TABLE case_evidence ADD COLUMN storage text NOT NULL DEFAULT 'db' CHECK (storage IN ('db','s3'));
ALTER TABLE case_evidence ADD COLUMN storage_key text;
ALTER TABLE case_evidence ADD CONSTRAINT case_evidence_where CHECK ((storage = 'db' AND data_enc IS NOT NULL) OR (storage = 's3' AND storage_key IS NOT NULL));
