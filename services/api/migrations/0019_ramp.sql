-- Converting between mobile money and MEC for a donor's wallet (docs/ramp.md). Two directions:
--   topup    the donor pays mobile money; the charity's reserve wallet sends the matching MEC to the donor's wallet.
--   cashout  the donor's wallet sends MEC to the charity's reserve wallet; the charity pays the matching mobile money.
-- At a fixed rate the charity sets (never a market price: test MEC has none). The charity carries the swap: a MEC reserve and a float of
-- each local currency, both kept to the cent here, with limits. A real ramp provider can replace the swap (RAMP_MODE=provider).

-- The charity's own reserve wallet: its key is sealed by the vault like a donor's, and it only sends to a donor's wallet (a top-up or a
-- refund). `paused` stops new orders without touching the ones in flight.
CREATE TABLE ramp_reserve (
  charity_id text PRIMARY KEY REFERENCES charities(id),
  address    text NOT NULL UNIQUE,
  sealed_key bytea NOT NULL,
  paused     boolean NOT NULL DEFAULT false,
  created_at timestamptz NOT NULL DEFAULT now()
);

-- What the charity holds in each local currency to pay cash-outs with. It grows when a donor's mobile money is collected and shrinks when a
-- cash-out is paid; an admin records real deposits and withdrawals so it matches the provider account. It never goes below zero.
CREATE TABLE ramp_float (
  charity_id    text NOT NULL REFERENCES charities(id),
  currency      text NOT NULL,
  balance_minor bigint NOT NULL DEFAULT 0 CHECK (balance_minor >= 0),
  updated_at    timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (charity_id, currency)
);

CREATE TABLE ramp_float_log (
  id          bigserial PRIMARY KEY,
  charity_id  text NOT NULL REFERENCES charities(id),
  currency    text NOT NULL,
  delta_minor bigint NOT NULL,
  reason      text NOT NULL,
  order_id    text,
  staff_id    text,
  created_at  timestamptz NOT NULL DEFAULT now()
);

-- status (topup):   awaiting_payment, collected, sending, completed, failed, expired, needs_review
-- status (cashout): sending, received, paying, completed, refunding, refunded, needs_review
CREATE TABLE ramp_orders (
  id           text PRIMARY KEY,
  charity_id   text NOT NULL REFERENCES charities(id),
  donor_id     text NOT NULL REFERENCES donors(id),
  kind         text NOT NULL CHECK (kind IN ('topup','cashout')),
  status       text NOT NULL,
  currency     text NOT NULL,
  local_minor  bigint NOT NULL CHECK (local_minor > 0),
  usd_cents    bigint NOT NULL CHECK (usd_cents > 0),
  units        text NOT NULL CHECK (units ~ '^[0-9]{1,40}$'),
  rate         text NOT NULL,
  spread_bps   integer NOT NULL,
  phone_enc    bytea,
  partner      text NOT NULL,
  wallet_tx    text,
  reserve_tx   text,
  attempts     integer NOT NULL DEFAULT 0,
  error        text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz
);
CREATE INDEX ramp_orders_open ON ramp_orders (created_at) WHERE status IN ('awaiting_payment','collected','sending','received','paying','refunding');
CREATE INDEX ramp_orders_donor ON ramp_orders (donor_id, created_at);

CREATE TABLE ramp_events (
  id         bigserial PRIMARY KEY,
  charity_id text NOT NULL REFERENCES charities(id),
  order_id   text NOT NULL REFERENCES ramp_orders(id),
  kind       text NOT NULL,
  detail     text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ramp_events_order ON ramp_events (order_id, id);

-- The sandbox partner's memory: what the pretend mobile-money network has been asked, and what it answered. Used only when
-- RAMP_PARTNER=simulated (test networks); a real partner keeps its own.
CREATE TABLE ramp_sim_requests (
  ref        text PRIMARY KEY,
  charity_id text NOT NULL REFERENCES charities(id),
  kind       text NOT NULL CHECK (kind IN ('collect','disburse')),
  state      text NOT NULL CHECK (state IN ('pending','paid','failed')),
  created_at timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE donor_challenges DROP CONSTRAINT donor_challenges_kind_check;
ALTER TABLE donor_challenges ADD CONSTRAINT donor_challenges_kind_check CHECK (kind IN ('register','login','add','recover','pay','cashout'));

DO $$
DECLARE t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['ramp_reserve','ramp_float','ramp_float_log','ramp_orders','ramp_events','ramp_sim_requests'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY charity_isolation ON %I USING (charity_id = current_setting(''app.charity_id'', true))', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
  END LOOP;
END $$;
