-- Glassbox initial schema (spec section 6).
-- Every table carries charity_id with row-level security.
-- *_enc columns hold envelope-encrypted personal data (per-charity data key, wrapped by KMS).
-- IDs are ULIDs stored as text.

CREATE TABLE charities (
  id          text PRIMARY KEY,
  name        text NOT NULL,
  root_did    text NOT NULL,
  created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE staff (
  id            text PRIMARY KEY,
  charity_id    text NOT NULL REFERENCES charities(id),
  display_name  text NOT NULL,
  role          text NOT NULL,
  passkey_cred  bytea,
  signing_did   text
);

CREATE TABLE rules (
  id           text PRIMARY KEY,
  charity_id   text NOT NULL REFERENCES charities(id),
  rule_id      text NOT NULL,
  version      int  NOT NULL,
  body         jsonb NOT NULL,
  status       text NOT NULL CHECK (status IN ('draft', 'published', 'retired')),
  approved_by  text REFERENCES staff(id),
  sig          text,
  log_index    bigint,
  UNIQUE (charity_id, rule_id, version)
);

CREATE TABLE donations (
  id                   text PRIMARY KEY,
  charity_id           text NOT NULL REFERENCES charities(id),
  program              text NOT NULL,
  amount               numeric NOT NULL CHECK (amount > 0),
  currency             text NOT NULL,
  donor_ref            text,
  tracking_token_hash  text NOT NULL,
  chain_tx             text,
  log_index            bigint
);

CREATE TABLE recipients (
  id               text PRIMARY KEY,
  charity_id       text NOT NULL REFERENCES charities(id),
  phone_enc        bytea,
  name_enc         bytea,
  salt_enc         bytea NOT NULL,
  identity_status  text NOT NULL DEFAULT 'unverified',
  created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE applications (
  id            text PRIMARY KEY,
  charity_id    text NOT NULL REFERENCES charities(id),
  recipient_id  text NOT NULL REFERENCES recipients(id),
  channel       text NOT NULL CHECK (channel IN ('sms', 'web')),
  status        text NOT NULL CHECK (status IN ('open', 'facts_pending', 'decided', 'paid', 'appeal')),
  docs_ref      text,
  created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE facts (
  application_id        text PRIMARY KEY REFERENCES applications(id),
  charity_id            text NOT NULL REFERENCES charities(id),
  schema_id             text NOT NULL,
  data                  jsonb NOT NULL,
  extracted_by_receipt  text,
  confirmed_at          timestamptz,
  facts_hash            text
);

CREATE TABLE decisions (
  id               text PRIMARY KEY,
  charity_id       text NOT NULL REFERENCES charities(id),
  application_id   text NOT NULL REFERENCES applications(id),
  rule_version_id  text NOT NULL REFERENCES rules(id),
  outcome          text NOT NULL CHECK (outcome IN ('approved', 'denied', 'review')),
  amount           numeric,
  reason_code      text,
  reason_text      text,
  needs_human      boolean NOT NULL DEFAULT false,
  log_index        bigint
);

CREATE TABLE approvals (
  id           text PRIMARY KEY,
  charity_id   text NOT NULL REFERENCES charities(id),
  decision_id  text NOT NULL REFERENCES decisions(id),
  payload      jsonb NOT NULL,
  sig          text NOT NULL,
  expires_at   timestamptz NOT NULL,
  used_at      timestamptz
);

CREATE TABLE delegations (
  id          text PRIMARY KEY,
  charity_id  text NOT NULL REFERENCES charities(id),
  agent_did   text NOT NULL,
  token_hash  text NOT NULL,
  caps        jsonb NOT NULL,
  expires_at  timestamptz NOT NULL,
  revoked_at  timestamptz,
  chain_tx    text,
  log_index   bigint
);

CREATE TABLE agent_actions (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  delegation_id  text NOT NULL REFERENCES delegations(id),
  tool           text NOT NULL,
  args_hash      text NOT NULL,
  result_hash    text,
  decision       text NOT NULL CHECK (decision IN ('allow', 'deny')),
  failed_check   text,
  log_index      bigint,
  ts             timestamptz NOT NULL DEFAULT now()
);

-- A payout can never be created twice for one decision, even on retries.
CREATE TABLE payouts (
  id               text PRIMARY KEY,
  charity_id       text NOT NULL REFERENCES charities(id),
  decision_id      text NOT NULL UNIQUE REFERENCES decisions(id),
  amount           numeric NOT NULL CHECK (amount > 0),
  rail             text NOT NULL,
  idempotency_key  text NOT NULL UNIQUE,
  tx_ref           text,
  status           text NOT NULL CHECK (status IN ('pending', 'sent', 'failed')),
  log_index        bigint,
  created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE appeals (
  id              text PRIMARY KEY,
  charity_id      text NOT NULL REFERENCES charities(id),
  application_id  text NOT NULL REFERENCES applications(id),
  opened_at       timestamptz NOT NULL DEFAULT now(),
  reviewer_id     text REFERENCES staff(id),
  outcome         text,
  reason_text     text,
  log_index       bigint
);

-- Log checkpoints are global (not per charity).
CREATE TABLE checkpoints (
  size            bigint PRIMARY KEY,
  root            bytea NOT NULL,
  signed_note     text NOT NULL,
  anchored_chain  text,
  anchored_tx     text,
  ts              timestamptz NOT NULL DEFAULT now()
);

-- Row-level security: each service connection sets app.charity_id.
DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY[
    'staff','rules','donations','recipients','applications','facts','decisions',
    'approvals','delegations','agent_actions','payouts','appeals'
  ] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format(
      'CREATE POLICY charity_isolation ON %I USING (charity_id = current_setting(''app.charity_id'', true))',
      t
    );
  END LOOP;
END $$;
