package storage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// longID is a message id too long for the thread indexes. Random, because
// Postgres compresses a repetitive one until it fits.
func longID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4000)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "<" + hex.EncodeToString(b) + "@long.test>"
}

func limitsDB(t *testing.T, ch byte) (*PostgreSQL, string) {
	t.Helper()
	_, db := threadTestDB(t)
	mb := makePubkey(ch)
	if _, err := db.EnsureMailbox(context.Background(), mb); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}
	return db, mb
}

func mustCreate(t *testing.T, db *PostgreSQL, e *Email) *Email {
	t.Helper()
	if err := db.CreateEmail(context.Background(), e); err != nil {
		t.Fatalf("create: %v", err)
	}
	return e
}

// Anybody can send a message with an absurdly long reference. It is stored,
// and still joins the conversation its usable reference names.
func TestOverlongReferenceIsIgnoredNotFatal(t *testing.T) {
	db, mb := limitsDB(t, 0x31)
	root := mustCreate(t, db, newEmail(mb, "<root@long.test>", "", "", "received"))
	reply := newEmail(mb, "<reply@long.test>", "", "", "received")
	refs := longID(t) + " <root@long.test>"
	reply.References = &refs
	mustCreate(t, db, reply)
	if *reply.ThreadID != *root.ThreadID {
		t.Error("the usable reference was not followed")
	}
}

// One stored message the indexes refuse must not keep the others from getting
// their conversation.
func TestBackfillSurvivesOneBadMessage(t *testing.T) {
	db, mb := limitsDB(t, 0x32)
	ctx := context.Background()
	bad, odd, a, b := uuid.New().String(), uuid.New().String(), uuid.New().String(), uuid.New().String()
	insertRaw(t, db, bad, mb, "<bad@long.test>", "")
	if _, err := db.db.ExecContext(ctx, `UPDATE emails SET references_header = $1 WHERE id = $2`, longID(t), bad); err != nil {
		t.Fatal(err)
	}
	insertRaw(t, db, odd, mb, "<odd@long.test>", "")
	insertRaw(t, db, a, mb, "<a@long.test>", "")
	insertRaw(t, db, b, mb, "<b@long.test>", "<a@long.test>")
	// "odd" is refused for a reason the length limit does not foresee.
	if _, err := db.db.ExecContext(ctx, `
		CREATE FUNCTION refuse_odd() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF NEW.message_id_norm = 'odd@long.test' THEN
				RAISE EXCEPTION 'refused' USING ERRCODE = '54000';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER refuse_odd BEFORE UPDATE ON emails FOR EACH ROW EXECUTE FUNCTION refuse_odd();
	`); err != nil {
		t.Fatal(err)
	}
	if err := db.BackfillThreads(ctx); err != nil {
		t.Errorf("BackfillThreads: %v", err)
	}
	var left int
	if err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM emails WHERE thread_id IS NULL`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d rows left without a conversation", left)
	}
	if getThreadID(t, db, a) != getThreadID(t, db, b) {
		t.Error("the reply did not join its conversation")
	}
}

// A stranger who knows one message id from each of two conversations must not
// be able to join them: deleting the result would delete real mail.
func TestReceivedMailNeverMergesTwoConversations(t *testing.T) {
	db, mb := limitsDB(t, 0x33)
	ctx := context.Background()
	bank := mustCreate(t, db, newEmail(mb, "<bank@m.test>", "", "bank@m.test", "received"))
	club := mustCreate(t, db, newEmail(mb, "<club@m.test>", "", "club@m.test", "received"))

	const joiner = "<joiner@evil.test>"
	for i, parent := range []string{"<bank@m.test>", "<club@m.test>"} {
		x := newEmail(mb, []string{"<x0@evil.test>", "<x1@evil.test>"}[i], parent, "x@evil.test", "received")
		refs := parent + " " + joiner
		x.References = &refs
		mustCreate(t, db, x)
	}
	both := newEmail(mb, joiner, "<bank@m.test>", "x@evil.test", "received")
	refs := "<bank@m.test> <club@m.test>"
	both.References = &refs
	mustCreate(t, db, both)

	tBank, tClub := getThreadID(t, db, bank.ID), getThreadID(t, db, club.ID)
	if tBank == tClub {
		t.Fatal("a stranger joined two conversations")
	}
	if got := getThreadID(t, db, both.ID); got != tBank && got != tClub {
		t.Error("the message joined neither conversation")
	}
	if _, err := db.DeleteThread(ctx, mb, tClub, []string{club.ID, bank.ID}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.ThreadExists(ctx, mb, tBank); err != nil || !ok {
		t.Errorf("deleting one conversation took the other: %v %v", ok, err)
	}
}

// Deleting a conversation keeps the reply being written in it, as archiving does.
func TestDeleteThreadKeepsDrafts(t *testing.T) {
	db, mb := limitsDB(t, 0x34)
	ctx := context.Background()
	root := mustCreate(t, db, newEmail(mb, "<root@del.test>", "", "", "received"))
	draft := mustCreate(t, db, newEmail(mb, "<draft@del.test>", "<root@del.test>", "me@del.test", "draft"))
	left, err := db.DeleteThread(ctx, mb, *root.ThreadID, []string{root.ID, draft.ID})
	if err != nil || left != 0 {
		t.Fatalf("left %d, err %v; a kept draft is not a message left behind", left, err)
	}
	deleted := func(id string) (gone bool) {
		if err := db.db.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM emails WHERE id = $1`, id).Scan(&gone); err != nil {
			t.Fatal(err)
		}
		return gone
	}
	if !deleted(root.ID) || deleted(draft.ID) {
		t.Errorf("deleted: message %v (want true), draft %v (want false)", deleted(root.ID), deleted(draft.ID))
	}
}

// A message that arrives between the question and the answer was not part of
// what the user agreed to delete.
func TestDeleteThreadTakesOnlyTheMessagesNamed(t *testing.T) {
	db, mb := limitsDB(t, 0x36)
	ctx := context.Background()
	shown := mustCreate(t, db, newEmail(mb, "<shown@del.test>", "", "", "received"))
	late := mustCreate(t, db, newEmail(mb, "<late@del.test>", "<shown@del.test>", "", "received"))
	left, err := db.DeleteThread(ctx, mb, *shown.ThreadID, []string{shown.ID})
	if err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Errorf("%d messages reported left, want 1", left)
	}
	msgs, err := db.GetThreadMessages(ctx, mb, *shown.ThreadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].ID != late.ID {
		t.Errorf("%d messages remain, want only the late one", len(msgs))
	}
}

// A conversation that holds nothing but a draft can be deleted.
func TestDeleteThreadOfOnlyADraft(t *testing.T) {
	db, mb := limitsDB(t, 0x37)
	ctx := context.Background()
	draft := mustCreate(t, db, newEmail(mb, "<only@del.test>", "", "me@del.test", "draft"))
	left, err := db.DeleteThread(ctx, mb, *draft.ThreadID, []string{draft.ID})
	if err != nil || left != 0 {
		t.Fatalf("left %d, err %v", left, err)
	}
	if ok, err := db.ThreadExists(ctx, mb, *draft.ThreadID); err != nil || ok {
		t.Errorf("the draft is still there: %v %v", ok, err)
	}
}

// A short search word matches ciphertext by accident, so encrypted mail is
// found by its subject only.
func TestSearchSkipsCiphertext(t *testing.T) {
	db, mb := limitsDB(t, 0x35)
	ctx := context.Background()
	plain := newEmail(mb, "<p@s.test>", "", "", "received")
	plain.Body = "meet at qzx"
	mustCreate(t, db, plain)
	sealed := newEmail(mb, "<e@s.test>", "", "", "received")
	sealed.Body, sealed.IsEncrypted = "AAqzxBB==", true
	mustCreate(t, db, sealed)

	f := &EmailFilter{Search: "qzx"}
	threads, total, err := db.ListThreads(ctx, mb, f, ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(threads) != 1 || threads[0].ID != plain.ID {
		t.Errorf("conversations found: %d, want only the plain message", total)
	}
	mails, total, err := db.ListEmails(ctx, mb, f, ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(mails) != 1 || mails[0].ID != plain.ID {
		t.Errorf("messages found: %d, want only the plain one", total)
	}
}

// A header can carry thousands of ids; only both ends are looked up.
func TestOnlyBothEndsOfALongReferenceListAreUsed(t *testing.T) {
	ids := make([]string, 5000)
	for i := range ids {
		ids[i] = fmt.Sprintf("<%d@refs.test>", i)
	}
	refs, parent := strings.Join(ids, " "), "<parent@refs.test>"
	got := collectRefIDsNorm(&parent, &refs)
	if len(got) != 201 {
		t.Fatalf("%d ids used, want 201", len(got))
	}
	for i, want := range map[int]string{0: "parent@refs.test", 1: "0@refs.test", 100: "99@refs.test", 101: "4900@refs.test", 200: "4999@refs.test"} {
		if got[i] != want {
			t.Errorf("id %d is %s, want %s", i, got[i], want)
		}
	}
}
