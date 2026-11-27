-- One row per text the gateway asked to send to a case's applicant. It exists to cap how often any
-- case can be texted (the agent chooses the words, never the number), and to show afterwards how
-- often it happened. It stores no phone number and no message text.
CREATE TABLE sms_sends (
  id             text PRIMARY KEY,
  charity_id     text NOT NULL REFERENCES charities(id),
  application_id text NOT NULL REFERENCES applications(id),
  at             timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sms_sends_recent ON sms_sends (application_id, at DESC);

ALTER TABLE sms_sends ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON sms_sends USING (charity_id = current_setting('app.charity_id', true));
ALTER TABLE sms_sends FORCE ROW LEVEL SECURITY;
