-- Donor accounts. A donor can keep a private profile: a passkey (or, where a programme allows it, an email address) opens it, and it holds
-- one wallet the service made for them. The donor pays a programme from that wallet by approving with their passkey; the API signs the
-- deposit with the wallet's key, which is kept sealed by the vault (a KMS-wrapped AES key, vault.go). See docs/donor-accounts.md.
--
-- Nothing here is written to the public log. An account is not named on it: a gift records the programme, amount and time, and is tied to an
-- account only in this private database.
CREATE TABLE donors (
  id                text PRIMARY KEY,
  charity_id        text NOT NULL REFERENCES charities(id),
  display_name      text NOT NULL,
  -- optional sign-in and notice address: sealed like an applicant's, found again through a keyed hash of the normalised address
  email_enc         bytea,
  email_hash        text,
  email_verified_at timestamptz,
  -- only the hash of the one-time recovery code is kept; spending it makes a new one
  recovery_hash     text,
  recovery_set_at   timestamptz,
  created_at        timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX donors_email ON donors (charity_id, email_hash) WHERE email_hash IS NOT NULL;
CREATE UNIQUE INDEX donors_recovery ON donors (recovery_hash) WHERE recovery_hash IS NOT NULL;

CREATE TABLE donor_credentials (
  id            text PRIMARY KEY,
  charity_id    text NOT NULL REFERENCES charities(id),
  donor_id      text NOT NULL REFERENCES donors(id),
  credential_id bytea NOT NULL UNIQUE,
  credential    jsonb NOT NULL,
  name          text NOT NULL,
  sign_count    bigint NOT NULL DEFAULT 0,
  clone_flagged boolean NOT NULL DEFAULT false,
  created_at    timestamptz NOT NULL DEFAULT now(),
  last_used_at  timestamptz,
  revoked_at    timestamptz
);
CREATE INDEX donor_credentials_donor ON donor_credentials (donor_id);

-- WebAuthn ceremony state. `payload` carries what the ceremony was issued for (the new account's name, or the programme and amount a payment
-- approval covers), so the finishing call cannot change it.
CREATE TABLE donor_challenges (
  id           text PRIMARY KEY,
  charity_id   text NOT NULL REFERENCES charities(id),
  kind         text NOT NULL CHECK (kind IN ('register','login','add','recover','pay')),
  session_data jsonb,
  donor_id     text,
  payload      jsonb NOT NULL DEFAULT '{}',
  created_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,
  used_at      timestamptz
);

CREATE TABLE donor_sessions (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  token_hash     text NOT NULL UNIQUE,
  donor_id       text NOT NULL REFERENCES donors(id),
  via            text NOT NULL CHECK (via IN ('passkey','email','recovery')),
  created_at     timestamptz NOT NULL DEFAULT now(),
  last_seen_at   timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  revoked_at     timestamptz,
  revoked_reason text
);
CREATE INDEX donor_sessions_donor ON donor_sessions (donor_id);

-- One wallet per donor. The key is made by the API and sealed (AES-256-GCM, row id as the associated data); it opens only to sign a deposit
-- into this charity's treasury that the donor approved.
CREATE TABLE donor_wallets (
  donor_id   text PRIMARY KEY REFERENCES donors(id),
  charity_id text NOT NULL REFERENCES charities(id),
  address    text NOT NULL UNIQUE,
  sealed_key bytea NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- Email one-time codes: the hash of the code, a few tries, a short life.
CREATE TABLE donor_otps (
  id         text PRIMARY KEY,
  charity_id text NOT NULL REFERENCES charities(id),
  purpose    text NOT NULL CHECK (purpose IN ('signin','signup','verify','pay')),
  email_hash text NOT NULL,
  email_enc  bytea,
  donor_id   text,
  payload    jsonb NOT NULL DEFAULT '{}',
  code_hash  text NOT NULL,
  attempts   integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  used_at    timestamptz
);
CREATE INDEX donor_otps_email ON donor_otps (email_hash, created_at);

-- A payment from a donor's wallet. It is written before anything is sent, so a stopped process leaves a trace the next read can finish.
--   sending       the deposit is being made
--   sent          the chain has the deposit; the gift is not recorded yet
--   recorded      the gift is on the public log
--   failed        nothing left the wallet
--   needs_review  something unusual: an operator looks before anything is retried
CREATE TABLE donor_payments (
  id           text PRIMARY KEY,
  charity_id   text NOT NULL REFERENCES charities(id),
  donor_id     text NOT NULL REFERENCES donors(id),
  program      text NOT NULL,
  amount_cents bigint NOT NULL CHECK (amount_cents > 0),
  donation_ref text NOT NULL UNIQUE,
  status       text NOT NULL CHECK (status IN ('sending','sent','recorded','failed','needs_review')),
  deposit_tx   text,
  donation_id  text,
  error        text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX donor_payments_donor ON donor_payments (donor_id, created_at);

-- What a programme allows donors to do with an email one-time code: sign up and approve a payment without a passkey. Off unless an admin
-- turns it on for the programme.
CREATE TABLE program_settings (
  charity_id     text NOT NULL REFERENCES charities(id),
  program        text NOT NULL,
  donor_email_otp boolean NOT NULL DEFAULT false,
  updated_at     timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (charity_id, program)
);

-- Who did what to an account (sign-ins, recoveries, email changes). Private to the charity.
CREATE TABLE donor_events (
  id         bigserial PRIMARY KEY,
  charity_id text NOT NULL REFERENCES charities(id),
  donor_id   text,
  kind       text NOT NULL,
  detail     text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX donor_events_donor ON donor_events (donor_id, id);

-- A gift can belong to an account, and the account keeps its tracking link (sealed) so it never has to be saved by hand.
ALTER TABLE donations ADD COLUMN donor_id text REFERENCES donors(id);
ALTER TABLE donations ADD COLUMN tracking_token_enc bytea;
CREATE INDEX donations_donor ON donations (donor_id) WHERE donor_id IS NOT NULL;

-- More than one link can open a gift's page: the one shown when it was made, and any issued later to a donor who lost it. The public log
-- commits to the first link's hash only; the others are private conveniences for the same page.
CREATE TABLE donation_links (
  token_hash  text PRIMARY KEY,
  charity_id  text NOT NULL REFERENCES charities(id),
  donation_id text NOT NULL REFERENCES donations(id),
  created_at  timestamptz NOT NULL DEFAULT now()
);

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY[
    'donors','donor_credentials','donor_challenges','donor_sessions','donor_wallets','donor_otps','donor_payments','program_settings','donor_events','donation_links'
  ] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format(
      'CREATE POLICY charity_isolation ON %I USING (charity_id = current_setting(''app.charity_id'', true))',
      t
    );
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
  END LOOP;
END $$;
