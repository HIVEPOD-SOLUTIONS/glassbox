-- Hardware attestation documents (AWS Nitro Enclaves), stored by content address.
--
-- An attestation document is 4 to 6 KB: too big to embed in a signed log record (an AWS KMS Ed25519
-- key signs at most 4096 bytes, docs/kms.md). The receipt on the log carries only the document's
-- SHA-256 and the measurements; the document itself lives here, is served at
-- GET /v1/attestations/{digest} and is verified again by every reader, so this table is not trusted.
--
-- The table is global (no charity_id, no row-level security): a document is public, immutable and
-- identified only by its hash. The columns beyond the bytes are what the API verified when it
-- stored the document, kept for operators and audits.
CREATE TABLE attestations (
  digest        text PRIMARY KEY CHECK (digest ~ '^sha256:[0-9a-f]{64}$'),
  doc           bytea NOT NULL CHECK (octet_length(doc) BETWEEN 1 AND 65536),
  module_id     text NOT NULL,
  timestamp_ms  bigint NOT NULL,
  pcr0          text NOT NULL,
  pcr1          text NOT NULL,
  pcr2          text NOT NULL,
  pcr8          text,
  public_key    text,
  root_sha256   text NOT NULL,
  test_root     boolean NOT NULL DEFAULT false,
  created_at    timestamptz NOT NULL DEFAULT now()
);
