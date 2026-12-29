package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// normMessageID normalises a single Message-ID value: trims whitespace and
// strips every leading '<' and every trailing '>' so that <<id@host>>,
// <id@host>, and id@host all produce the same string.
func normMessageID(id string) string {
	id = strings.TrimSpace(id)
	for strings.HasPrefix(id, "<") {
		id = id[1:]
	}
	for strings.HasSuffix(id, ">") {
		id = id[:len(id)-1]
	}
	return strings.TrimSpace(id)
}

// normIDs splits a space-separated References or In-Reply-To header into
// individual normalised ids, deduplicating them. The returned slice is nil
// when there are no non-empty ids.
func normIDs(refs string) []string {
	if refs == "" {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, part := range strings.Fields(refs) {
		n := normMessageID(part)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// collectRefIDsNorm merges the In-Reply-To and References fields of an email
// into a single deduplicated slice of normalised ids.
func collectRefIDsNorm(inReplyTo, references *string) []string {
	var raw []string
	if inReplyTo != nil && *inReplyTo != "" {
		raw = append(raw, *inReplyTo)
	}
	if references != nil && *references != "" {
		raw = append(raw, strings.Fields(*references)...)
	}
	seen := map[string]struct{}{}
	var out []string
	for _, part := range raw {
		n := normMessageID(part)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ComputeSenderCheck derives the sender_check value from receipt-time results.
// Rules (in priority order):
//  1. Nostr signature verified for the From address → "nostr"
//  2. DKIM passes, or SPF passes → "domain"
//     (a PASS on either wins, so forwarded mail is not warned about)
//  3. At least one of SPF/DKIM ran AND at least one result was an explicit
//     failure AND none passed → "failed"
//  4. Otherwise → "none"
func ComputeSenderCheck(
	nostrVerified bool,
	spfResult *transport.SPFCheckResult,
	dkimResult *transport.DKIMVerificationResult,
) string {
	if nostrVerified {
		return "nostr"
	}

	// "SPF none or neutral" → "none" per the design; only an explicit pass or
	// fail (including softfail, temperror, permerror) counts as "ran".
	spfRan := spfResult != nil &&
		spfResult.Result != transport.SPFNone &&
		spfResult.Result != transport.SPFNeutral &&
		spfResult.Result != ""
	spfPass := spfResult != nil && spfResult.Result == transport.SPFPass
	spfFail := spfRan && !spfPass

	dkimRan := dkimResult != nil && len(dkimResult.Signatures) > 0
	dkimPass := dkimResult != nil && dkimResult.Valid
	dkimFail := dkimRan && !dkimPass

	if spfPass || dkimPass {
		return "domain"
	}
	if (spfFail || dkimFail) && !spfPass && !dkimPass {
		return "failed"
	}
	return "none"
}

// threadEmailTx assigns thread_id to email and applies late-parent merging
// inside the already-open transaction tx.  The advisory lock on the mailbox
// must be held by the caller BEFORE this function is called.
//
// Steps:
//  1. If the email has parent ids in ref_ids_norm, find the most recent
//     row in the same mailbox whose message_id_norm is in that set → take
//     its thread_id as this message's thread.
//  2. Otherwise start a new thread (random UUID).
//  3. Set email.ThreadID.
//  4. Late-parent merge: find rows whose ref_ids_norm contains this message's
//     message_id_norm and whose thread_id differs from the chosen one; move
//     ALL rows of those orphan threads to this message's thread.
func threadEmailTx(ctx context.Context, tx *sql.Tx, email *Email) error {
	msgNorm := normMessageID(func() string {
		if email.MessageID != nil {
			return *email.MessageID
		}
		return ""
	}())

	// Step 1: look up an existing thread from the parent ids.
	var chosenThreadID string
	if len(email.RefIDsNorm) > 0 {
		row := tx.QueryRowContext(ctx, `
			SELECT COALESCE(thread_id::text, id::text)
			FROM emails
			WHERE mailbox_pubkey = $1
			  AND message_id_norm = ANY($2)
			  AND deleted_at IS NULL
			ORDER BY created_at DESC
			LIMIT 1
		`, email.MailboxPubkey, pq.Array(email.RefIDsNorm))
		if err := row.Scan(&chosenThreadID); err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("threading parent lookup: %w", err)
		}
	}

	// Step 2: assign or create thread.
	if chosenThreadID == "" {
		chosenThreadID = uuid.New().String()
	}
	email.ThreadID = &chosenThreadID

	// Step 3: late-parent merge – rows in this mailbox that name this message
	// as a parent but were assigned a different thread.
	if msgNorm != "" {
		rows, err := tx.QueryContext(ctx, `
			SELECT DISTINCT COALESCE(thread_id::text, id::text)
			FROM emails
			WHERE mailbox_pubkey = $1
			  AND ref_ids_norm @> ARRAY[$2]::text[]
			  AND COALESCE(thread_id::text, id::text) != $3
			  AND deleted_at IS NULL
		`, email.MailboxPubkey, msgNorm, chosenThreadID)
		if err != nil {
			return fmt.Errorf("threading late-parent lookup: %w", err)
		}
		var orphanThreadIDs []string
		for rows.Next() {
			var tid string
			if err := rows.Scan(&tid); err != nil {
				_ = rows.Close()
				return fmt.Errorf("threading late-parent scan: %w", err)
			}
			orphanThreadIDs = append(orphanThreadIDs, tid)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("threading late-parent rows: %w", err)
		}

		if len(orphanThreadIDs) > 0 {
			// Move all rows carrying an orphan thread_id into the chosen thread.
			// Rows that have thread_id IS NULL (COALESCE produced the row's own
			// id) need their thread_id set directly.
			for _, orphan := range orphanThreadIDs {
				if _, err := tx.ExecContext(ctx, `
					UPDATE emails
					SET thread_id = $1::uuid
					WHERE mailbox_pubkey = $2
					  AND (thread_id = $3::uuid OR (thread_id IS NULL AND id = $3::uuid))
					  AND deleted_at IS NULL
				`, chosenThreadID, email.MailboxPubkey, orphan); err != nil {
					return fmt.Errorf("threading merge orphan thread %s: %w", orphan, err)
				}
			}
		}
	}

	return nil
}

// ThreadSummary holds the data for one row in a group=thread list response.
type ThreadSummary struct {
	ThreadID     string
	MessageCount int
	UnreadCount  int
	Participants []string // distinct from_address newest first, up to 3

	// Fields from the newest message in the thread (folder-scoped):
	ID             string
	FromAddress    string
	Subject        string
	Folder         string
	CreatedAt      time.Time
	ReadAt         *time.Time
	IsEncrypted    bool
	SenderCheck    *string
	Labels         []string
	HasAttachments bool
	NostrVerified  bool
}
