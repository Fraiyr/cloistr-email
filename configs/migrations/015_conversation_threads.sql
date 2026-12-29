-- Conversation threading columns (migration 015).
--
-- Four nullable columns on email.emails; none changes existing data or any
-- existing constraint. All indexes are created IF NOT EXISTS.
--
-- thread_id      : opaque server-assigned UUID grouping a conversation.
--                  NULL until BackfillThreads fills old rows; reads use
--                  COALESCE(thread_id, id) so an unfilled row is a solo thread.
-- message_id_norm: normalised Message-ID (whitespace trimmed, all leading '<'
--                  and trailing '>' stripped). Stored so lookups by normalised
--                  value are index-driven without recomputing every row.
-- ref_ids_norm   : normalised In-Reply-To + References IDs (array, same
--                  normalisation). GIN index drives "who names this ID as a
--                  parent" lookups during threading.
-- sender_check   : receipt-time verdict. Values: nostr, domain, failed, none.
--                  NULL for rows stored before this migration.

ALTER TABLE email.emails
    ADD COLUMN IF NOT EXISTS thread_id      UUID,
    ADD COLUMN IF NOT EXISTS message_id_norm TEXT,
    ADD COLUMN IF NOT EXISTS ref_ids_norm   TEXT[],
    ADD COLUMN IF NOT EXISTS sender_check   TEXT;

-- Thread list: one GROUP BY per (mailbox_pubkey, thread_id) with ORDER BY
-- newest message.  Covers both the grouped list and per-thread fetches.
CREATE INDEX IF NOT EXISTS idx_emails_thread
    ON email.emails (mailbox_pubkey, thread_id, created_at)
    WHERE thread_id IS NOT NULL;

-- Parent lookup: "does any row in this mailbox have message_id_norm in my
-- ref set?"  Needed during CreateEmail threading step 2.
CREATE INDEX IF NOT EXISTS idx_emails_message_id_norm
    ON email.emails (mailbox_pubkey, message_id_norm)
    WHERE message_id_norm IS NOT NULL;

-- Late-parent lookup: "which rows in this mailbox name a given id in their
-- ref_ids_norm array?"  GIN is the right choice for array containment.
CREATE INDEX IF NOT EXISTS idx_emails_ref_ids_norm
    ON email.emails USING GIN (ref_ids_norm)
    WHERE ref_ids_norm IS NOT NULL;

-- Backfill scan: rows still waiting for a thread, oldest first. Stays tiny
-- once the backfill has run, so the periodic rerun costs almost nothing.
CREATE INDEX IF NOT EXISTS idx_emails_unthreaded
    ON email.emails (created_at)
    WHERE thread_id IS NULL;
