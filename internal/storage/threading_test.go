package storage

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/configs"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// threadTestDB creates a fresh throwaway Postgres, runs all migrations through
// 015, and sets the database-level search_path so the unqualified table names
// resolve to email.*.  Returns the connection URL and a PostgreSQL instance.
//
// The DB-level search_path means additional sql.DB connections opened from the
// URL also get the right schema without further configuration.
func threadTestDB(t *testing.T) (dbURL string, pg *PostgreSQL) {
	t.Helper()
	adminURL := os.Getenv("TEST_PG_ADMIN_URL")
	if adminURL == "" {
		t.Skip("set TEST_PG_ADMIN_URL to run threading tests against a real Postgres")
	}
	admin, err := sql.Open("postgres", adminURL)
	if err != nil {
		t.Fatalf("open admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	name := fmt.Sprintf("thr_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("create db: %v", err)
	}
	// Set the database-level default so every new connection inherits it.
	if _, err := admin.Exec(`ALTER DATABASE ` + name + ` SET search_path = email, public`); err != nil {
		t.Fatalf("set search_path on db: %v", err)
	}

	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatalf("parse admin url: %v", err)
	}
	u.Path = "/" + name
	dbURL = u.String()

	rawDB, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() {
		_ = rawDB.Close()
		_, _ = admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
	})

	m, err := NewMigrator(rawDB, configs.SQL, zap.NewNop())
	if err != nil {
		t.Fatalf("NewMigrator: %v", err)
	}
	if err := m.Run(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return dbURL, NewPostgresForTesting(rawDB, zap.NewNop())
}

// makePubkey returns a 64-char hex-looking test pubkey.
func makePubkey(ch byte) string { return strings.Repeat(fmt.Sprintf("%02x", ch), 32) }

// newEmail is a minimal Email struct for CreateEmail.
func newEmail(mailbox, msgID, inReplyTo, fromAddr, direction string) *Email {
	var msgIDPtr, irtPtr *string
	if msgID != "" {
		msgIDPtr = &msgID
	}
	if inReplyTo != "" {
		irtPtr = &inReplyTo
	}
	if fromAddr == "" {
		fromAddr = "sender@test.example"
	}
	if direction == "" {
		direction = "received"
	}
	return &Email{
		MailboxPubkey: mailbox,
		MessageID:     msgIDPtr,
		InReplyTo:     irtPtr,
		FromAddress:   fromAddr,
		ToAddress:     "recv@test.example",
		Subject:       "Test",
		Body:          "Body text",
		Direction:     direction,
	}
}

// insertRaw bypasses CreateEmail and writes a row that has no normalised
// threading columns (message_id_norm = NULL, ref_ids_norm = NULL,
// thread_id = NULL), simulating a row stored before migration 015.
func insertRaw(t *testing.T, db *PostgreSQL, id, mailbox, msgID, inReplyTo string) {
	t.Helper()
	var msgIDArg, irtArg interface{}
	if msgID != "" {
		msgIDArg = msgID
	}
	if inReplyTo != "" {
		irtArg = inReplyTo
	}
	_, err := db.db.ExecContext(context.Background(), `
		INSERT INTO emails
			(id, mailbox_pubkey, message_id, in_reply_to,
			 from_address, to_address, subject, body,
			 direction, status, folder)
		VALUES ($1, $2, $3, $4,
			'sender@legacy.test', 'recv@legacy.test', 'Legacy subject', 'Legacy body',
			'received', 'active', 'INBOX')
	`, id, mailbox, msgIDArg, irtArg)
	if err != nil {
		t.Fatalf("insertRaw %s: %v", id, err)
	}
}

// getThreadID reads COALESCE(thread_id::text, id::text) for a row.
func getThreadID(t *testing.T, db *PostgreSQL, rowID string) string {
	t.Helper()
	var tid string
	if err := db.db.QueryRowContext(context.Background(),
		`SELECT COALESCE(thread_id::text, id::text) FROM emails WHERE id = $1`, rowID,
	).Scan(&tid); err != nil {
		t.Fatalf("getThreadID(%s): %v", rowID, err)
	}
	return tid
}

// ───────────────────────────────────────────────────────────────────────────
// Test 1: normalisation
// ───────────────────────────────────────────────────────────────────────────

// TestNormalisationDoubleAndSingleBracketThreadTogether verifies that an email
// with Message-ID <<id@x>> (double brackets, as stored before the !236 bug fix)
// threads together with a reply whose In-Reply-To carries <id@x> (single bracket).
func TestNormalisationDoubleAndSingleBracketThreadTogether(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x01)

	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// Email A: Message-ID stored with double brackets (old bug format).
	eA := newEmail(mb, "<<doubled@norm.test>>", "", "", "received")
	if err := db.CreateEmail(ctx, eA); err != nil {
		t.Fatalf("create A: %v", err)
	}

	// Email B: In-Reply-To with single bracket — same underlying id.
	eB := newEmail(mb, "<reply@norm.test>", "<doubled@norm.test>", "", "sent")
	if err := db.CreateEmail(ctx, eB); err != nil {
		t.Fatalf("create B: %v", err)
	}

	if *eA.ThreadID != *eB.ThreadID {
		t.Errorf("double-bracket and single-bracket IDs are in different threads: A=%s B=%s",
			*eA.ThreadID, *eB.ThreadID)
	}
}

// TestNormalisationBackfillGroupsOldBracketedIDs inserts two rows via raw SQL
// (no normalised columns, no thread_id) with doubled-bracket Message-IDs and a
// single-bracket In-Reply-To that references the first. BackfillThreads must
// normalise them, detect the parent relationship, and assign both the same
// thread_id.
func TestNormalisationBackfillGroupsOldBracketedIDs(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x02)

	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	id1 := uuid.New().String()
	id2 := uuid.New().String()
	// Row 1: original message; Message-ID with doubled angle-brackets (pre-fix bug).
	insertRaw(t, db, id1, mb, "<<orig@backfill.test>>", "")
	// Row 2: reply; In-Reply-To with single bracket — normalises to the same id.
	insertRaw(t, db, id2, mb, "<reply@backfill.test>", "<orig@backfill.test>")

	if err := db.BackfillThreads(ctx); err != nil {
		t.Fatalf("BackfillThreads: %v", err)
	}

	tid1 := getThreadID(t, db, id1)
	tid2 := getThreadID(t, db, id2)
	if tid1 != tid2 {
		t.Errorf("backfill did not normalise brackets: row1 thread=%s row2 thread=%s", tid1, tid2)
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test 2: late-parent P-C-G
// ───────────────────────────────────────────────────────────────────────────

// TestLateParentPCGAllMoveToPThread exercises the late-parent merge (design
// step 4): child C arrives before parent P, grandchild G replies to C.  When P
// finally arrives it names C as its child; ALL rows carrying C's thread_id (C
// and G) must move to P's thread in that same transaction.
func TestLateParentPCGAllMoveToPThread(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x03)

	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// C arrives without its parent P.
	eC := newEmail(mb, "<C@pcg.test>", "<P@pcg.test>", "", "received")
	if err := db.CreateEmail(ctx, eC); err != nil {
		t.Fatalf("create C: %v", err)
	}
	tidC := *eC.ThreadID // should be a new thread (P not yet present)

	// G replies to C → joins C's thread.
	eG := newEmail(mb, "<G@pcg.test>", "<C@pcg.test>", "", "received")
	if err := db.CreateEmail(ctx, eG); err != nil {
		t.Fatalf("create G: %v", err)
	}
	if *eG.ThreadID != tidC {
		t.Fatalf("G should join C's thread: got %s want %s", *eG.ThreadID, tidC)
	}

	// P finally arrives with message-ID that C referenced.
	eP := newEmail(mb, "<P@pcg.test>", "", "", "received")
	if err := db.CreateEmail(ctx, eP); err != nil {
		t.Fatalf("create P: %v", err)
	}
	tidP := *eP.ThreadID

	// C's old thread must have been entirely absorbed into P's thread.
	if tidP == tidC {
		t.Fatal("P must start a new thread (or take C's thread) — it cannot be tidC since P arrived after C created tidC")
	}

	tidCNow := getThreadID(t, db, eC.ID)
	tidGNow := getThreadID(t, db, eG.ID)

	if tidCNow != tidP {
		t.Errorf("C should be in P's thread after P arrived: got %s want %s", tidCNow, tidP)
	}
	if tidGNow != tidP {
		t.Errorf("G should be in P's thread after P arrived: got %s want %s", tidGNow, tidP)
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test 3: concurrent storage
// ───────────────────────────────────────────────────────────────────────────

// TestConcurrentMessagesEndInOneThread stores two messages that both reference
// the same parent from two goroutines simultaneously.  Run with -race; the per-
// mailbox advisory lock must serialise threading so both end up in the parent's
// thread without a race condition.
func TestConcurrentMessagesEndInOneThread(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x04)

	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// Insert the common parent first so both goroutines will find it.
	parent := newEmail(mb, "<parent@concurrent.test>", "", "", "received")
	if err := db.CreateEmail(ctx, parent); err != nil {
		t.Fatalf("create parent: %v", err)
	}
	wantThread := *parent.ThreadID

	type result struct {
		tid string
		err error
	}
	ch := make(chan result, 2)

	// Two goroutines simultaneously store children that reference the parent.
	for i := 0; i < 2; i++ {
		go func(i int) {
			e := newEmail(mb,
				fmt.Sprintf("<child%d@concurrent.test>", i),
				"<parent@concurrent.test>",
				"", "received")
			err := db.CreateEmail(ctx, e)
			tid := ""
			if e.ThreadID != nil {
				tid = *e.ThreadID
			}
			ch <- result{tid: tid, err: err}
		}(i)
	}

	var threadIDs [2]string
	for i := 0; i < 2; i++ {
		r := <-ch
		if r.err != nil {
			t.Errorf("goroutine %d: %v", i, r.err)
		}
		threadIDs[i] = r.tid
	}

	if threadIDs[0] != wantThread {
		t.Errorf("child 0 thread=%s want parent's thread=%s", threadIDs[0], wantThread)
	}
	if threadIDs[1] != wantThread {
		t.Errorf("child 1 thread=%s want parent's thread=%s", threadIDs[1], wantThread)
	}
	if threadIDs[0] != threadIDs[1] {
		t.Errorf("children ended up in different threads: %s vs %s", threadIDs[0], threadIDs[1])
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test 4: index scan EXPLAIN
// ───────────────────────────────────────────────────────────────────────────

// TestExplainUsesNormIndexes generates 20 000 rows in one mailbox, runs
// VACUUM ANALYZE, then checks that EXPLAIN on the two threading lookup queries
// uses idx_emails_message_id_norm and idx_emails_ref_ids_norm respectively
// (not a sequential scan).
func TestExplainUsesNormIndexes(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x05)

	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// Bulk-insert 10 000 root messages (each in its own thread) with
	// message_id_norm populated; skip thread_id so we do not hit the advisory
	// lock path and keep the insert fast.
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO emails
			(id, mailbox_pubkey, message_id, message_id_norm,
			 from_address, to_address, subject, body,
			 direction, status, folder, thread_id)
		SELECT
			gen_random_uuid(),
			$1,
			'msg' || i || '@explain.test',
			'msg' || i || '@explain.test',
			'alice@test.example', 'bob@test.example',
			'Subject', 'Body',
			'received', 'active', 'INBOX',
			gen_random_uuid()
		FROM generate_series(1, 10000) i
	`, mb); err != nil {
		t.Fatalf("bulk insert roots: %v", err)
	}

	// Bulk-insert 10 000 replies with ref_ids_norm populated.
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO emails
			(id, mailbox_pubkey, message_id, message_id_norm,
			 ref_ids_norm,
			 from_address, to_address, subject, body,
			 direction, status, folder, thread_id)
		SELECT
			gen_random_uuid(),
			$1,
			'reply' || i || '@explain.test',
			'reply' || i || '@explain.test',
			ARRAY['msg' || i || '@explain.test'],
			'bob@test.example', 'alice@test.example',
			'Re: Subject', 'Reply',
			'received', 'active', 'INBOX',
			gen_random_uuid()
		FROM generate_series(1, 10000) i
	`, mb); err != nil {
		t.Fatalf("bulk insert replies: %v", err)
	}

	// Update statistics so the planner makes informed decisions.
	if _, err := db.db.ExecContext(ctx, `VACUUM ANALYZE emails`); err != nil {
		t.Fatalf("vacuum analyze: %v", err)
	}

	// ── Parent lookup (message_id_norm index) ──────────────────────────────
	parentQ := fmt.Sprintf(`
		EXPLAIN (FORMAT TEXT)
		SELECT COALESCE(thread_id::text, id::text)
		FROM emails
		WHERE mailbox_pubkey = '%s'
		  AND message_id_norm = ANY(ARRAY['msg5000@explain.test'])
		  AND deleted_at IS NULL
		ORDER BY created_at DESC
		LIMIT 1
	`, mb)
	plan1 := explainPlan(t, db, parentQ)
	if !strings.Contains(plan1, "idx_emails_message_id_norm") {
		t.Errorf("parent lookup does not use idx_emails_message_id_norm.\nPlan:\n%s", plan1)
	}

	// ── Late-parent lookup (GIN ref_ids_norm index) ────────────────────────
	lateParentQ := fmt.Sprintf(`
		EXPLAIN (FORMAT TEXT)
		SELECT DISTINCT COALESCE(thread_id::text, id::text)
		FROM emails
		WHERE mailbox_pubkey = '%s'
		  AND ref_ids_norm @> ARRAY['msg5000@explain.test']::text[]
		  AND COALESCE(thread_id::text, id::text) != 'aaaaaaaa-0000-0000-0000-000000000000'
		  AND deleted_at IS NULL
	`, mb)
	plan2 := explainPlan(t, db, lateParentQ)
	if !strings.Contains(plan2, "idx_emails_ref_ids_norm") {
		t.Errorf("late-parent lookup does not use idx_emails_ref_ids_norm.\nPlan:\n%s", plan2)
	}
}

// explainPlan runs a bare EXPLAIN query and returns the joined text output.
func explainPlan(t *testing.T, db *PostgreSQL, query string) string {
	t.Helper()
	rows, err := db.db.QueryContext(context.Background(), query)
	if err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("EXPLAIN scan: %v", err)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// ───────────────────────────────────────────────────────────────────────────
// Test 8: backfill advisory lock
// ───────────────────────────────────────────────────────────────────────────

// TestBackfillOnlyOneRunsConcurrently simulates two replicas starting
// BackfillThreads at the same time. Only the one that wins the session-level
// advisory lock does the work; the other skips. After both return, every row
// that had thread_id IS NULL is assigned one (correct + idempotent).
func TestBackfillOnlyOneRunsConcurrently(t *testing.T) {
	dbURL, db := threadTestDB(t)
	ctx := context.Background()
	mb := makePubkey(0x08)

	if _, err := db.EnsureMailbox(ctx, mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}

	// Insert 5 rows without threading columns (pre-015 state).
	for i := 0; i < 5; i++ {
		id := uuid.New().String()
		insertRaw(t, db, id, mb, fmt.Sprintf("<backfill%d@lock.test>", i), "")
	}

	// Second instance: separate connection pool, same database (another replica).
	rawDB2, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Fatalf("open second db: %v", err)
	}
	t.Cleanup(func() { _ = rawDB2.Close() })
	db2 := NewPostgresForTesting(rawDB2, zap.NewNop())

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, inst := range []*PostgreSQL{db, db2} {
		wg.Add(1)
		go func(i int, inst *PostgreSQL) {
			defer wg.Done()
			errs[i] = inst.BackfillThreads(ctx)
		}(i, inst)
	}
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Errorf("instance %d: BackfillThreads returned error: %v", i, e)
		}
	}

	// All rows must now have a thread_id.
	var missing int
	if err := db.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM emails WHERE thread_id IS NULL AND mailbox_pubkey = $1`, mb,
	).Scan(&missing); err != nil {
		t.Fatalf("count missing thread_ids: %v", err)
	}
	if missing > 0 {
		t.Errorf("BackfillThreads left %d rows without thread_id", missing)
	}

	// Idempotency: a rerun processes 0 rows and returns nil.
	if err := db.BackfillThreads(ctx); err != nil {
		t.Errorf("second BackfillThreads (idempotency): %v", err)
	}
}

// ───────────────────────────────────────────────────────────────────────────
// Test 9: mailbox isolation
// ───────────────────────────────────────────────────────────────────────────

// TestMailboxIsolationThreadIDFromOtherMailboxEmpty verifies that
// GetThreadMessages with a valid thread_id from mailbox A returns an empty
// slice when called with mailbox B's pubkey — the same query the handler uses
// to decide whether to respond 404.
func TestMailboxIsolationThreadIDFromOtherMailboxEmpty(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mbA := makePubkey(0x0a)
	mbB := makePubkey(0x0b)

	for _, mb := range []string{mbA, mbB} {
		if _, err := db.EnsureMailbox(ctx, mb); err != nil {
			t.Fatalf("ensure mailbox %s: %v", mb, err)
		}
	}

	// Store a message in mailbox A — it gets a thread_id.
	eA := newEmail(mbA, "<iso@mb-a.test>", "", "", "received")
	if err := db.CreateEmail(ctx, eA); err != nil {
		t.Fatalf("create eA: %v", err)
	}
	threadA := *eA.ThreadID

	// GetThreadMessages for A's thread_id but using B's pubkey.
	msgs, err := db.GetThreadMessages(ctx, mbB, threadA)
	if err != nil {
		t.Fatalf("GetThreadMessages: %v", err)
	}
	if len(msgs) != 0 {
		t.Errorf("GetThreadMessages with wrong mailbox returned %d messages, want 0", len(msgs))
	}
}

// TestMailboxIsolationReferencesNeverCrossMailboxes verifies that a message in
// mailbox A whose References list names a message-ID that belongs to mailbox B
// does not get assigned B's thread: it starts its own thread in A.
func TestMailboxIsolationReferencesNeverCrossMailboxes(t *testing.T) {
	_, db := threadTestDB(t)
	ctx := context.Background()
	mbA := makePubkey(0x0c)
	mbB := makePubkey(0x0d)

	for _, mb := range []string{mbA, mbB} {
		if _, err := db.EnsureMailbox(ctx, mb); err != nil {
			t.Fatalf("ensure mailbox: %v", err)
		}
	}

	// Message in mailbox B with a known message-ID.
	eBMsgID := "<msg-in-b@cross.test>"
	eB := newEmail(mbB, eBMsgID, "", "", "received")
	if err := db.CreateEmail(ctx, eB); err != nil {
		t.Fatalf("create eB: %v", err)
	}

	// Message in mailbox A that references B's message-ID.  Threading must
	// search only within mailbox A, so it must NOT find eB and must start a
	// new thread for A.
	eA := newEmail(mbA, "<msg-in-a@cross.test>", eBMsgID, "", "received")
	if err := db.CreateEmail(ctx, eA); err != nil {
		t.Fatalf("create eA: %v", err)
	}

	// A's thread must be a new, separate UUID (not B's thread).
	if *eA.ThreadID == *eB.ThreadID {
		t.Errorf("cross-mailbox reference incorrectly merged: A thread = B thread = %s", *eA.ThreadID)
	}

	// A's thread must contain only eA.
	msgs, err := db.GetThreadMessages(ctx, mbA, *eA.ThreadID)
	if err != nil {
		t.Fatalf("GetThreadMessages A: %v", err)
	}
	if len(msgs) != 1 || msgs[0].ID != eA.ID {
		t.Errorf("A's thread should contain only eA; got %d messages", len(msgs))
	}
}
