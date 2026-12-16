-- Reissuing a lost tracking link replaces the old ones: a link that was lost may also have been found by someone else. The public log keeps
-- the first link's hash as the record of the gift, but the page no longer opens from a revoked link.
ALTER TABLE donations ADD COLUMN primary_link_revoked_at timestamptz;
ALTER TABLE donation_links ADD COLUMN revoked_at timestamptz;
