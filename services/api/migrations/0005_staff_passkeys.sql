-- Passkey (WebAuthn) sign-in for charity staff. See docs/passkeys.md.
-- Nothing here is written to the public log; staff ids are the only identifiers stored in events.

-- One row per registered authenticator. `credential` is the go-webauthn credential record
-- (public key, flags, signature counter); credential_id and sign_count are copied out so they can
-- be indexed and inspected. A credential is never deleted: revoking sets revoked_at.
CREATE TABLE staff_credentials (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  staff_id       text NOT NULL REFERENCES staff(id),
  credential_id  bytea NOT NULL UNIQUE,
  credential     jsonb NOT NULL,
  name           text NOT NULL,
  sign_count     bigint NOT NULL DEFAULT 0,
  clone_flagged  boolean NOT NULL DEFAULT false,
  created_at     timestamptz NOT NULL DEFAULT now(),
  last_used_at   timestamptz,
  revoked_at     timestamptz,
  revoked_by     text REFERENCES staff(id)
);
CREATE INDEX staff_credentials_staff ON staff_credentials (staff_id);

-- Single-use, expiring links an admin creates for a named staff member. Only the hash of the
-- token is stored.
CREATE TABLE staff_enrollments (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  staff_id       text NOT NULL REFERENCES staff(id),
  token_hash     text NOT NULL UNIQUE,
  created_by     text REFERENCES staff(id),   -- null when an operator made it with cmd/staff-enroll
  created_at     timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  used_at        timestamptz,
  credential_id  text REFERENCES staff_credentials(id)
);
CREATE INDEX staff_enrollments_staff ON staff_enrollments (staff_id);

-- WebAuthn ceremony state: the challenge and what it was issued for. Single use, short expiry.
CREATE TABLE staff_challenges (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  kind           text NOT NULL CHECK (kind IN ('register', 'login')),
  session_data   jsonb NOT NULL,
  staff_id       text REFERENCES staff(id),
  enrollment_id  text REFERENCES staff_enrollments(id),
  created_at     timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  used_at        timestamptz
);

-- Sign-in sessions. The browser holds an opaque random id; only its hash is stored.
CREATE TABLE staff_sessions (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  token_hash     text NOT NULL UNIQUE,
  staff_id       text NOT NULL REFERENCES staff(id),
  credential_id  text NOT NULL REFERENCES staff_credentials(id),
  created_at     timestamptz NOT NULL DEFAULT now(),
  last_seen_at   timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  revoked_at     timestamptz,
  revoked_reason text
);
CREATE INDEX staff_sessions_staff ON staff_sessions (staff_id);

-- Who signed in, who enrolled, who revoked what. Private to the charity.
CREATE TABLE staff_auth_events (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  kind           text NOT NULL,
  staff_id       text REFERENCES staff(id),   -- the person the event is about
  actor_id       text REFERENCES staff(id),   -- who did it, when that is someone else
  credential_id  text REFERENCES staff_credentials(id),
  detail         text,
  ts             timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX staff_auth_events_ts ON staff_auth_events (ts);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY[
    'staff_credentials','staff_enrollments','staff_challenges','staff_sessions','staff_auth_events'
  ] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format(
      'CREATE POLICY charity_isolation ON %I USING (charity_id = current_setting(''app.charity_id'', true))',
      t
    );
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
  END LOOP;
END $$;
