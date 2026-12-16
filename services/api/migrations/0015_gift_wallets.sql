-- A donor who has no wallet to sign with is given a one-time deposit address instead. The API makes a fresh secp256k1 key for the gift, keeps
-- it sealed with the vault (a KMS-wrapped AES key, vault.go), and watches the address. When the gift arrives it deposits the money into the
-- treasury contract with the gift's donation_ref and records the gift from that chain transaction, the same way a pasted hash is recorded.
-- The key is used once and only for this. See gift_wallet.go.
--
-- status:
--   awaiting_funds  the address exists and has not been paid enough yet
--   depositing      the money arrived and the deposit into the treasury is being sent (or retried)
--   recorded        the treasury holds it and the gift is on the public log
--   expired         nothing arrived before `expires_at`; the key is kept in case something arrives later
--   needs_review    something unusual (a send that may or may not have landed, or repeated failures): an operator looks before anything is retried
CREATE TABLE gift_wallets (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  address        text NOT NULL UNIQUE,
  sealed_key     bytea NOT NULL,
  program        text NOT NULL,
  donation_ref   text NOT NULL UNIQUE,
  amount_cents   bigint NOT NULL CHECK (amount_cents > 0),
  -- the gift in the treasury's smallest units plus the fee the deposit transaction costs: what the donor is asked to send
  required_units text NOT NULL CHECK (required_units ~ '^[0-9]{1,40}$'),
  denom          text NOT NULL,
  status         text NOT NULL CHECK (status IN ('awaiting_funds','depositing','recorded','expired','needs_review')),
  balance_units  text NOT NULL DEFAULT '0',
  deposit_tx     text,
  donation_id    text,
  tracking_token text,
  error          text,
  attempts       integer NOT NULL DEFAULT 0,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now(),
  expires_at     timestamptz NOT NULL,
  funded_at      timestamptz,
  recorded_at    timestamptz
);
CREATE INDEX gift_wallets_open ON gift_wallets (status, created_at) WHERE status IN ('awaiting_funds','depositing');

CREATE TABLE gift_wallet_events (
  id         bigserial PRIMARY KEY,
  charity_id text NOT NULL REFERENCES charities(id),
  wallet_id  text NOT NULL REFERENCES gift_wallets(id),
  kind       text NOT NULL,
  detail     text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gift_wallet_events_wallet ON gift_wallet_events (wallet_id, id);

ALTER TABLE gift_wallets ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON gift_wallets USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE gift_wallets FORCE ROW LEVEL SECURITY;
ALTER TABLE gift_wallet_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON gift_wallet_events USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE gift_wallet_events FORCE ROW LEVEL SECURITY;
