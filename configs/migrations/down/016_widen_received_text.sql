-- Down for 016_widen_received_text. NOT run by the migrator (it only reads
-- migrations/*.sql); apply by hand, then delete the schema_migrations row:
--
--   DELETE FROM email.schema_migrations WHERE version = '016_widen_received_text';
--
-- FAILS, changing nothing, if any stored value is longer than the old limit.
-- Rolling back only the code does not need this: older code works with TEXT.

BEGIN;
ALTER TABLE email.attachments
    ALTER COLUMN filename     TYPE VARCHAR(255),
    ALTER COLUMN content_type TYPE VARCHAR(100);
ALTER TABLE email.emails
    ALTER COLUMN message_id   TYPE VARCHAR(255),
    ALTER COLUMN from_address TYPE VARCHAR(255),
    ALTER COLUMN cc           TYPE VARCHAR(255);
COMMIT;
