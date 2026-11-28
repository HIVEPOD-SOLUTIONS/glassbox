-- Requests to change the on-chain treasury's admin controls, staged by one administrator and (except for the
-- safety actions) approved by a second before the API signs and sends anything. See treasury_admin.go.
--
-- `msg` is the exact contract message that will be sent, byte for byte (so text, not jsonb, which would re-space it), kept so an
-- approver reads what they approve and so a later audit can compare it with the transaction. `tx_hash` is set once the chain reports the transaction
-- included. status:
--   pending      waiting for a second administrator
--   executing    claimed by an approver, being sent (a row stuck here means the API stopped mid-send: check the chain)
--   executed     included in a block with success
--   failed       refused by the node, or failed in a block: `error` says why, nothing changed on chain
--   unconfirmed  accepted by the node but not seen in a block in time: it may still land, check `tx_hash` on chain
--   rejected     an administrator declined it; withdrawn when the requester did
CREATE TABLE treasury_actions (
  id            text PRIMARY KEY,
  charity_id    text NOT NULL REFERENCES charities(id),
  action        text NOT NULL,
  params        jsonb NOT NULL DEFAULT '{}'::jsonb,
  msg           text NOT NULL,
  status        text NOT NULL CHECK (status IN ('pending','executing','executed','failed','unconfirmed','rejected')),
  requested_by  text NOT NULL REFERENCES staff(id),
  requested_at  timestamptz NOT NULL DEFAULT now(),
  note          text,
  decided_by    text REFERENCES staff(id),
  decided_at    timestamptz,
  tx_hash       text,
  error         text
);
CREATE INDEX treasury_actions_recent ON treasury_actions (charity_id, requested_at DESC);
-- Only one identical request may wait at a time.
CREATE UNIQUE INDEX treasury_actions_one_pending ON treasury_actions (charity_id, action, md5(params::text)) WHERE status = 'pending';

ALTER TABLE treasury_actions ENABLE ROW LEVEL SECURITY;
CREATE POLICY charity_isolation ON treasury_actions USING (charity_id = current_setting('app.charity_id', true));
