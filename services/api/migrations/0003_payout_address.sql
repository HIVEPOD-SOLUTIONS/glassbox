-- Optional on-chain payout address for a recipient. When set, it replaces the recipient row id as
-- the middle input of the approval's recipient commitment, so the treasury contract can recompute
-- the commitment from the revealed chain address: sha256(salt || address || case_id).
-- Nullable: recipients without one keep the original commitment (salt || recipient id || case id).
-- Row-level security already covers recipients; a new column needs no new policy.
ALTER TABLE recipients ADD COLUMN payout_address text
  CHECK (payout_address IS NULL OR payout_address ~ '^[a-z0-9]{1,83}1[a-z0-9]{6,}$');
