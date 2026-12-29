-- Columns filled from a received message's own headers, widened to TEXT.
--
-- They were VARCHAR(255) (content_type 100), so a message with a longer Cc
-- list, Message-ID, From or attachment name could not be stored at all. A
-- sender may legitimately exceed those lengths; the message size limit bounds
-- them instead.
--
-- VARCHAR to TEXT changes only the catalog: no table rewrite, no index
-- rebuild. It takes a brief ACCESS EXCLUSIVE lock, bounded by the migrator's
-- lock_timeout (10s). No row changes.
--
-- Down: configs/migrations/down/016_widen_received_text.sql (not run by the
-- migrator; apply by hand).

ALTER TABLE email.emails
    ALTER COLUMN message_id   TYPE TEXT,
    ALTER COLUMN from_address TYPE TEXT,
    ALTER COLUMN cc           TYPE TEXT;

ALTER TABLE email.attachments
    ALTER COLUMN filename     TYPE TEXT,
    ALTER COLUMN content_type TYPE TEXT;
