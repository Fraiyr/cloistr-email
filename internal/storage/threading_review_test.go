package storage

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestThreadExistsIsScopedToMailbox: thread actions answer 404 for a thread
// that is not the caller's. ThreadExists is the check they use.
func TestThreadExistsIsScopedToMailbox(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mbA, mbB := makePubkey(0x1a), makePubkey(0x1b)
	for _, mb := range []string{mbA, mbB} {
		if _, err := db.EnsureMailbox(ctx, mb); err != nil {
			t.Fatalf("ensure mailbox: %v", err)
		}
	}
	e := newEmail(mbA, "<exists@a.test>", "", "", "received")
	if err := db.CreateEmail(ctx, e); err != nil {
		t.Fatalf("create: %v", err)
	}

	check := func(mb, thread string, want bool) {
		t.Helper()
		got, err := db.ThreadExists(ctx, mb, thread)
		if err != nil {
			t.Fatalf("ThreadExists: %v", err)
		}
		if got != want {
			t.Errorf("ThreadExists = %v, want %v", got, want)
		}
	}
	check(mbA, *e.ThreadID, true)
	check(mbB, *e.ThreadID, false)
	check(mbA, uuid.New().String(), false)

	// A row the backfill has not reached yet (thread_id NULL) is its own
	// thread, addressed by its row id.
	legacy := uuid.New().String()
	insertRaw(t, db, legacy, mbA, "<legacy@a.test>", "")
	check(mbA, legacy, true)
	check(mbB, legacy, false)

	if _, err := db.DeleteThread(ctx, mbA, *e.ThreadID, []string{e.ID}); err != nil {
		t.Fatalf("DeleteThread: %v", err)
	}
	check(mbA, *e.ThreadID, false)
}

// TestBackfillHoldsItsLockUntilDone: the backfill's session lock must stay
// held for the whole run and be free afterwards. Taken through the pool, the
// lock lived on whichever connection ran the first statement: with no idle
// connections kept, that connection closed at once, the lock went with it,
// and a second replica could run the backfill at the same time.
func TestBackfillHoldsItsLockUntilDone(t *testing.T) {
	dbURL, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x1c)
	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO emails (id, mailbox_pubkey, message_id, from_address, to_address,
		                    subject, body, direction, status, folder)
		SELECT gen_random_uuid(), $1, '<bulk' || g || '@lock.test>', 'a@lock.test', 'b@lock.test',
		       's', 'b', 'received', 'active', 'INBOX'
		FROM generate_series(1, 3000) g
	`, mb); err != nil {
		t.Fatalf("bulk insert: %v", err)
	}

	// Every statement through the pool gets a fresh connection.
	db.db.SetMaxIdleConns(0)

	watcher, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Fatalf("open watcher: %v", err)
	}
	defer func() { _ = watcher.Close() }()
	lockHeld := func() bool {
		var n int
		if err := watcher.QueryRowContext(ctx, `
			SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND granted
			  AND ((classid::bigint << 32) | objid::bigint) = $1
		`, backfillLockKey).Scan(&n); err != nil {
			t.Fatalf("pg_locks: %v", err)
		}
		return n > 0
	}

	done := make(chan error, 1)
	go func() { done <- db.BackfillThreads(ctx) }()

	samples, held := 0, 0
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("BackfillThreads: %v", err)
			}
			running = false
		default:
			samples++
			if lockHeld() {
				held++
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	if samples < 3 {
		t.Skipf("backfill finished in %d samples; too fast to observe", samples)
	}
	if held*2 < samples {
		t.Errorf("lock held in %d of %d samples while the backfill ran; want nearly all", held, samples)
	}
	if lockHeld() {
		t.Error("lock still held after the backfill returned")
	}
	var left int
	if err := db.db.QueryRowContext(ctx,
		`SELECT count(*) FROM emails WHERE thread_id IS NULL`).Scan(&left); err != nil {
		t.Fatalf("count: %v", err)
	}
	if left != 0 {
		t.Errorf("%d rows left without a thread", left)
	}
}

// TestThreadActionsLeaveDraftsAndSentAlone: archiving a conversation keeps
// its draft reply in Drafts, and mark-unread touches only received mail, as
// mark-read does.
func TestThreadActionsLeaveDraftsAndSentAlone(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x1d)
	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}
	recv := newEmail(mb, "<root@scope.test>", "", "bob@scope.test", "received")
	if err := db.CreateEmail(ctx, recv); err != nil {
		t.Fatalf("create received: %v", err)
	}
	sent := newEmail(mb, "<sent@scope.test>", "<root@scope.test>", "me@scope.test", "sent")
	if err := db.CreateEmail(ctx, sent); err != nil {
		t.Fatalf("create sent: %v", err)
	}
	draft := newEmail(mb, "<draft@scope.test>", "<sent@scope.test>", "me@scope.test", "draft")
	if err := db.CreateEmail(ctx, draft); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	thread := *recv.ThreadID
	for _, e := range []*Email{sent, draft} {
		if *e.ThreadID != thread {
			t.Fatalf("setup: %s not in the thread", e.Direction)
		}
	}
	// Sent mail and drafts carry a read time of their own; mark-unread must not clear it.
	if _, err := db.db.ExecContext(ctx,
		`UPDATE emails SET read_at = CURRENT_TIMESTAMP WHERE id = ANY($1::uuid[])`,
		"{"+recv.ID+","+sent.ID+","+draft.ID+"}"); err != nil {
		t.Fatalf("set read: %v", err)
	}

	if err := db.MarkThreadUnread(ctx, mb, thread); err != nil {
		t.Fatalf("MarkThreadUnread: %v", err)
	}
	readAt := func(id string) bool {
		var r sql.NullTime
		if err := db.db.QueryRowContext(ctx, `SELECT read_at FROM emails WHERE id = $1`, id).Scan(&r); err != nil {
			t.Fatalf("read_at: %v", err)
		}
		return r.Valid
	}
	if readAt(recv.ID) {
		t.Error("received message still read after mark-unread")
	}
	if !readAt(sent.ID) || !readAt(draft.ID) {
		t.Error("mark-unread cleared read_at on sent mail or a draft")
	}

	if err := db.ArchiveThread(ctx, mb, thread); err != nil {
		t.Fatalf("ArchiveThread: %v", err)
	}
	folder := func(id string) string {
		var f string
		if err := db.db.QueryRowContext(ctx, `SELECT folder FROM emails WHERE id = $1`, id).Scan(&f); err != nil {
			t.Fatalf("folder: %v", err)
		}
		return f
	}
	if got := folder(recv.ID); got != "Archive" {
		t.Errorf("received message folder %q after archive, want Archive", got)
	}
	if got := folder(sent.ID); got != "Archive" {
		t.Errorf("sent message folder %q after archive, want Archive", got)
	}
	if got := folder(draft.ID); got != "Drafts" {
		t.Errorf("draft folder %q after archive, want Drafts", got)
	}
}
