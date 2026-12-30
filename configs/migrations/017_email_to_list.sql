-- Everyone a message was addressed to (its To header), comma separated.
--
-- to_address holds one address: the one a received copy was delivered to, or
-- the first recipient of a sent one. Reply-all needs the others.
--
-- Additive: one nullable column, no backfill (the header of older messages was
-- not kept), so readers fall back to to_address. Not indexed: a long list would
-- exceed what a btree entry can hold and refuse the message.
--
-- Down: configs/migrations/down/017_email_to_list.sql (not run by the
-- migrator; apply by hand).

ALTER TABLE email.emails
    ADD COLUMN IF NOT EXISTS to_list TEXT;
