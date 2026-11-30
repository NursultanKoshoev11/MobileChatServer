-- Refresh-token rotation used to revoke the old token the moment the new one
-- was issued. A client whose response never arrived (mobile network drop, a
-- 15s timeout, the app killed mid-request) was then left holding a token the
-- server had already revoked, and its next attempt signed the user out: a new
-- SMS code to get back in.
--
-- replaced_by records which token superseded this one, so a replaced token can
-- still buy one more rotation for as long as its successor was never used. The
-- old token stops working the moment the successor is used, which is also how
-- replay of a token the client did receive is recognised.
--
-- Rows written before this migration have replaced_by IS NULL. Rotated ones
-- among them also have revoked_at set, so they stay rejected exactly as before.
-- No index is needed: a successor is fetched by id (primary key).
ALTER TABLE refresh_tokens
    ADD COLUMN IF NOT EXISTS replaced_by TEXT,
    ADD COLUMN IF NOT EXISTS replaced_at TIMESTAMPTZ;
