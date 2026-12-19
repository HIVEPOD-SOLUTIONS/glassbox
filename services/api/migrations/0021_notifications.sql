-- Notifications for every role (docs/notifications.md, "Every role"): email, text and browser push, each chosen by the person it is for.
-- A channel is on for someone only when they switched it on (notify_prefs, off by default; for an applicant the existing recipients.notify_sms
-- and notify_email are the switches). A platform setting (EMAIL_ENABLED, SMS_ENABLED, a mailer, an SMS sender, push keys) only decides whether a
-- channel CAN be used: it never turns one on for anyone. Within a channel a person can also switch single events off (notify_event_prefs).

-- Contacts that people in these roles did not have before. Sealed in the vault like the others (row-bound AES-GCM).
ALTER TABLE staff  ADD COLUMN email_enc bytea;
ALTER TABLE staff  ADD COLUMN phone_enc bytea;
ALTER TABLE donors ADD COLUMN phone_enc bytea;

CREATE TABLE notify_prefs (
  charity_id   text NOT NULL REFERENCES charities(id),
  subject_kind text NOT NULL CHECK (subject_kind IN ('donor','applicant','staff')),
  subject_id   text NOT NULL,
  channel      text NOT NULL CHECK (channel IN ('email','sms','push')),
  enabled      boolean NOT NULL DEFAULT false,
  PRIMARY KEY (subject_kind, subject_id, channel)
);

-- A row only ever records a switch turned OFF or back ON; no row means the event follows the channel.
CREATE TABLE notify_event_prefs (
  charity_id   text NOT NULL REFERENCES charities(id),
  subject_kind text NOT NULL CHECK (subject_kind IN ('donor','applicant','staff')),
  subject_id   text NOT NULL,
  event        text NOT NULL,
  enabled      boolean NOT NULL,
  PRIMARY KEY (subject_kind, subject_id, event)
);

-- One browser (or installed app) that a person allowed to receive push. endpoint_enc and keys_enc are sealed: the endpoint is a capability to
-- send to that browser. endpoint_hash finds it again without opening it.
CREATE TABLE push_subscriptions (
  id            text PRIMARY KEY,
  charity_id    text NOT NULL REFERENCES charities(id),
  subject_kind  text NOT NULL CHECK (subject_kind IN ('donor','applicant','staff')),
  subject_id    text NOT NULL,
  endpoint_hash text NOT NULL UNIQUE,
  endpoint_enc  bytea NOT NULL,
  keys_enc      bytea NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX push_subscriptions_subject ON push_subscriptions (subject_kind, subject_id);

-- What happened, written in the transaction of the event it reports. dedupe makes a repeated event send once.
CREATE TABLE notify_outbox (
  id           text PRIMARY KEY,
  charity_id   text NOT NULL REFERENCES charities(id),
  subject_kind text NOT NULL CHECK (subject_kind IN ('donor','applicant','staff')),
  subject_id   text NOT NULL,
  event        text NOT NULL,
  params       jsonb NOT NULL DEFAULT '{}',
  dedupe       text NOT NULL,
  created_at   timestamptz NOT NULL DEFAULT now(),
  UNIQUE (subject_kind, subject_id, event, dedupe)
);

-- One row per channel to send on. status: pending, sent, failed (given up after a few tries), skipped (the person turned it off, or the contact
-- went away, before it was sent).
CREATE TABLE notify_deliveries (
  id         text PRIMARY KEY,
  charity_id text NOT NULL REFERENCES charities(id),
  outbox_id  text NOT NULL REFERENCES notify_outbox(id),
  channel    text NOT NULL CHECK (channel IN ('email','sms','push')),
  status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','failed','skipped')),
  attempts   integer NOT NULL DEFAULT 0,
  last_error text,
  next_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  sent_at    timestamptz,
  UNIQUE (outbox_id, channel)
);
CREATE INDEX notify_deliveries_pending ON notify_deliveries (created_at) WHERE status = 'pending';

ALTER TABLE notify_prefs ENABLE ROW LEVEL SECURITY;
ALTER TABLE notify_event_prefs ENABLE ROW LEVEL SECURITY;
ALTER TABLE push_subscriptions ENABLE ROW LEVEL SECURITY;
ALTER TABLE notify_outbox ENABLE ROW LEVEL SECURITY;
ALTER TABLE notify_deliveries ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON notify_prefs USING (charity_id = current_setting('app.charity_id', true));
CREATE POLICY charity_isolation ON notify_event_prefs USING (charity_id = current_setting('app.charity_id', true));
CREATE POLICY charity_isolation ON push_subscriptions USING (charity_id = current_setting('app.charity_id', true));
CREATE POLICY charity_isolation ON notify_outbox USING (charity_id = current_setting('app.charity_id', true));
CREATE POLICY charity_isolation ON notify_deliveries USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE notify_prefs FORCE ROW LEVEL SECURITY;
ALTER TABLE notify_event_prefs FORCE ROW LEVEL SECURITY;
ALTER TABLE push_subscriptions FORCE ROW LEVEL SECURITY;
ALTER TABLE notify_outbox FORCE ROW LEVEL SECURITY;
ALTER TABLE notify_deliveries FORCE ROW LEVEL SECURITY;
