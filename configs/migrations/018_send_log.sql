-- One row per message handed to other mail servers (migration 018).
--
-- The abuse watch counted from outbound_queue, which nothing writes to, so it
-- saw no sends at all. This holds only what counting needs: who sent, how many
-- recipients, and how many of them were refused as unknown. No recipient, no
-- subject, no text. message_id attributes a bounce that comes back later.
--
-- Rows are removed after 14 days (PurgeSendLog). A new, empty table: nothing
-- existing changes, and an older server simply does not write to it.

CREATE TABLE IF NOT EXISTS email.send_log (
    id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    sender_pubkey TEXT NOT NULL,
    message_id    TEXT NOT NULL,
    recipients    INTEGER NOT NULL,
    refused       INTEGER NOT NULL,
    sent_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_send_log_sent_at ON email.send_log (sent_at);
CREATE INDEX IF NOT EXISTS idx_send_log_message_id ON email.send_log (message_id);
