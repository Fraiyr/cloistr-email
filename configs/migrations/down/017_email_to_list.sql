-- Down for 017_email_to_list. NOT run by the migrator (it only reads
-- migrations/*.sql); apply by hand, then delete the schema_migrations row:
--
--   DELETE FROM email.schema_migrations WHERE version = '017_email_to_list';
--
-- Loses the other recipients of messages stored since 017. Rolling back only
-- the code does not need this.

ALTER TABLE email.emails DROP COLUMN IF EXISTS to_list;
