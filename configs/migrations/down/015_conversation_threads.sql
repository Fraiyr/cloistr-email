-- Down for 015_conversation_threads. NOT run by the migrator (it only reads
-- migrations/*.sql); apply by hand, then delete the schema_migrations row:
--
--   DELETE FROM email.schema_migrations WHERE version = '015_conversation_threads';
--
-- Dropping these columns removes all computed threading data permanently.
-- thread_id IS NOT stored content (it is derived); message_id_norm and
-- ref_ids_norm are derived from message_id / in_reply_to / references_header
-- which are still present. sender_check cannot be recomputed after the fact.
-- Check first:
--
--   SELECT count(*) FROM email.emails WHERE thread_id IS NOT NULL;

DROP INDEX IF EXISTS email.idx_emails_ref_ids_norm;
DROP INDEX IF EXISTS email.idx_emails_message_id_norm;
DROP INDEX IF EXISTS email.idx_emails_thread;
DROP INDEX IF EXISTS email.idx_emails_unthreaded;

ALTER TABLE email.emails
    DROP COLUMN IF EXISTS sender_check,
    DROP COLUMN IF EXISTS ref_ids_norm,
    DROP COLUMN IF EXISTS message_id_norm,
    DROP COLUMN IF EXISTS thread_id;
