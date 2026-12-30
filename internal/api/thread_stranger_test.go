package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"net/url"
	"os"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"github.com/gorilla/mux"
	"go.uber.org/zap"

	_ "github.com/lib/pq"
)

// ───────────────────────────────────────────────────────────────────────────
// DB bootstrap (mirrors contacts_test.go#testDB but named separately to avoid
// name collision and to register the two mailboxes we need for this file).
// ───────────────────────────────────────────────────────────────────────────

const (
	strangerTestUser  = "cc00000000000000000000000000000000000000000000000000000000000000"
	strangerTestUser2 = "dd00000000000000000000000000000000000000000000000000000000000000"
)

func strangerTestDB(t *testing.T) *storage.PostgreSQL {
	t.Helper()
	adminURL := os.Getenv("TEST_PG_ADMIN_URL")
	if adminURL == "" {
		t.Skip("set TEST_PG_ADMIN_URL to run thread stranger tests against a real Postgres")
	}
	admin, err := sql.Open("postgres", adminURL)
	if err != nil {
		t.Fatalf("open admin: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	name := fmt.Sprintf("stranger_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("create db: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
	})

	u, _ := url.Parse(adminURL)
	u.Path = "/" + name
	sqlDB, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	db := storage.NewPostgresForTesting(sqlDB, zap.NewNop())
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := sqlDB.Exec(`SET search_path TO email, public`); err != nil {
		t.Fatalf("search_path: %v", err)
	}
	for _, pk := range []string{strangerTestUser, strangerTestUser2} {
		if _, err := db.EnsureMailbox(context.Background(), pk); err != nil {
			t.Fatalf("ensure mailbox %s: %v", pk, err)
		}
	}
	return db
}

// callGetThread calls GetThreadV2 directly (no router) by injecting the user
// pubkey into the context and setting mux path vars.
func callGetThread(handler *EmailHandler, pubkey, threadID string, peek bool) *httptest.ResponseRecorder {
	path := "/api/v2/email/thread/" + threadID
	if peek {
		path += "?peek=1"
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, pubkey))
	req = mux.SetURLVars(req, map[string]string{"thread_id": threadID})
	w := httptest.NewRecorder()
	handler.GetThreadV2(w, req)
	return w
}

// insertTestEmail stores an email via CreateEmail and returns the struct with
// the assigned thread_id.
func insertTestEmail(
	t *testing.T,
	db *storage.PostgreSQL,
	mailbox, msgID, inReplyTo, fromAddr, toAddr, direction, senderCheck string,
) *storage.Email {
	t.Helper()
	var msgIDPtr, irtPtr, scPtr *string
	if msgID != "" {
		msgIDPtr = &msgID
	}
	if inReplyTo != "" {
		irtPtr = &inReplyTo
	}
	if senderCheck != "" {
		scPtr = &senderCheck
	}
	e := &storage.Email{
		MailboxPubkey: mailbox,
		MessageID:     msgIDPtr,
		InReplyTo:     irtPtr,
		FromAddress:   fromAddr,
		ToAddress:     toAddr,
		Subject:       "Thread test",
		Body:          "Body text",
		Direction:     direction,
		SenderCheck:   scPtr,
	}
	if err := db.CreateEmail(context.Background(), e); err != nil {
		t.Fatalf("insertTestEmail: %v", err)
	}
	return e
}

// ───────────────────────────────────────────────────────────────────────────
// Test 7: stranger in a conversation
// ───────────────────────────────────────────────────────────────────────────

// TestStrangerInConversationNewParticipantFlag checks that GetThreadV2 marks
// a received message whose From address was absent from all earlier messages
// as new_participant=true, while known senders are false.
//
// Thread layout (oldest first, all in the same mailbox):
//
//	Msg 0 (sent, Alice→Bob): from=alice@test, to=bob@test
//	  seenAddresses after: {alice@test, bob@test}
//	Msg 1 (received, Bob→Alice): from=bob@test → known → new_participant=false
//	  seenAddresses after: {alice@test, bob@test}
//	Msg 2 (received, Charlie→Alice): from=charlie@test → unknown → new_participant=true
//	  seenAddresses after: {alice@test, bob@test, charlie@test}
//	Msg 3 (received, forged Bob): from=bob@test (copied), sender_check=failed
//	  → known → new_participant=false, but sender_check="failed" in response
func TestStrangerInConversationNewParticipantFlag(t *testing.T) {
	db := strangerTestDB(t)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	const (
		alice   = "alice@thread.test"
		bob     = "bob@thread.test"
		charlie = "charlie@stranger.test"
		user    = strangerTestUser
	)

	// Msg 0: sent by Alice (the user) to Bob — seeds {alice, bob} in participants.
	m0 := insertTestEmail(t, db, user, "<m0@thread.test>", "", alice, bob, "sent", "")

	// Msg 1: reply from Bob — bob is already a known participant.
	m1 := insertTestEmail(t, db, user, "<m1@thread.test>", "<m0@thread.test>", bob, alice, "received", "domain")

	// Msg 2: Charlie appears for the first time — must be flagged new_participant.
	m2 := insertTestEmail(t, db, user, "<m2@thread.test>", "<m1@thread.test>", charlie, alice, "received", "none")

	// Msg 3: forged From "bob@thread.test" with sender_check=failed.
	// Bob is a known participant, so new_participant must be false.
	m3 := insertTestEmail(t, db, user, "<m3@thread.test>", "<m2@thread.test>", bob, alice, "received", "failed")

	// All four should be in the same thread (they form a reply chain).
	threadID := *m0.ThreadID
	for _, msg := range []*storage.Email{m1, m2, m3} {
		if *msg.ThreadID != threadID {
			t.Fatalf("message %s not in expected thread %s (got %s)", msg.ID, threadID, *msg.ThreadID)
		}
	}

	// Call the handler.
	w := callGetThread(handler, user, threadID, false)
	if w.Code != http.StatusOK {
		t.Fatalf("GetThreadV2: code=%d body=%s", w.Code, w.Body.String())
	}

	var resp struct {
		ThreadID string `json:"thread_id"`
		Messages []struct {
			ID             string `json:"id"`
			From           string `json:"from"`
			NewParticipant bool   `json:"new_participant"`
			SenderCheck    string `json:"sender_check"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if len(resp.Messages) != 4 {
		t.Fatalf("expected 4 messages, got %d", len(resp.Messages))
	}

	// Map by ID for easier access.
	type msgMeta struct {
		from        string
		newPart     bool
		senderCheck string
	}
	byID := map[string]msgMeta{}
	for _, m := range resp.Messages {
		byID[m.ID] = msgMeta{from: m.From, newPart: m.NewParticipant, senderCheck: m.SenderCheck}
	}

	// Msg 0 (sent): new_participant must never be set for outbound.
	if m := byID[m0.ID]; m.newPart {
		t.Errorf("msg0 (sent) has new_participant=true; sent messages must never be flagged")
	}
	if m := byID[m0.ID]; m.from != alice {
		t.Errorf("msg0 From=%q want %q", m.from, alice)
	}

	// Msg 1 (Bob → known): not a new participant.
	if m := byID[m1.ID]; m.newPart {
		t.Errorf("msg1 (Bob, known participant) has new_participant=true")
	}

	// Msg 2 (Charlie → unknown): must be flagged.
	if m := byID[m2.ID]; !m.newPart {
		t.Errorf("msg2 (Charlie, first appearance) has new_participant=false; want true")
	}
	// Full sender address must be present (not just display name).
	if m := byID[m2.ID]; m.from != charlie {
		t.Errorf("msg2 From=%q want %q", m.from, charlie)
	}

	// Msg 3 (forged Bob): known address → not new, but sender_check shows "failed".
	if m := byID[m3.ID]; m.newPart {
		t.Errorf("msg3 (forged Bob address, known) has new_participant=true; want false")
	}
	if m := byID[m3.ID]; m.senderCheck != "failed" {
		t.Errorf("msg3 sender_check=%q want %q", m.senderCheck, "failed")
	}
	// The forged message shows full From address so the reader can spot it.
	if m := byID[m3.ID]; m.from != bob {
		t.Errorf("msg3 From=%q want %q", m.from, bob)
	}
}

// TestNewcomerMark: whoever opened the conversation, and whoever they addressed,
// belong to it. Anybody else is new until the user has written to them, however
// often they write themselves or whom they copy in.
func TestNewcomerMark(t *testing.T) {
	db := strangerTestDB(t)
	handler := NewEmailHandler(email.NewService(nil, nil, nil, db, zap.NewNop()), zap.NewNop())
	const me, alice, carol, eve, mal = "me@n.test", "alice@n.test", "carol@n.test", "eve@n.test", "mal@n.test"
	parent := ""
	n := 0
	add := func(from, to, direction string) string {
		n++
		id := fmt.Sprintf("<n%d@n.test>", n)
		e := insertTestEmail(t, db, strangerTestUser, id, parent, from, to, direction, "")
		parent = id
		return e.ID
	}
	opener := add(alice, me+", "+carol, "received")
	carolAnswers := add(carol, me, "received")
	eveFirst := add(eve, me+", "+mal, "received")
	eveAgain := add(eve, me, "received")
	malJoins := add(mal, me, "received")

	marks := func() map[string]bool {
		t.Helper()
		got, err := db.GetEmail(context.Background(), opener)
		if err != nil {
			t.Fatal(err)
		}
		w := callGetThread(handler, strangerTestUser, *got.ThreadID, true)
		var resp GetThreadResponse
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Messages) != n {
			t.Fatalf("%d messages, want %d", len(resp.Messages), n)
		}
		out := map[string]bool{}
		for _, m := range resp.Messages {
			out[m.ID] = m.NewParticipant
		}
		return out
	}
	check := func(got map[string]bool, name, id string, want bool) {
		t.Helper()
		if got[id] != want {
			t.Errorf("%s: marked new = %v, want %v", name, got[id], want)
		}
	}
	got := marks()
	check(got, "the opener", opener, false)
	check(got, "somebody the opener addressed", carolAnswers, false)
	check(got, "a stranger", eveFirst, true)
	check(got, "the stranger's second message", eveAgain, true)
	check(got, "somebody the stranger brought", malJoins, true)

	add(me, eve, "draft")
	check(marks(), "a draft is not an answer", eveAgain, true)
	add(me, eve, "sent")
	got = marks()
	check(got, "the stranger, once answered", eveAgain, false)
	check(got, "their friend, not answered", malJoins, true)
}

// TestThreadNamesTheUsersOwnAddresses: Reply all and the Reply button leave
// them out.
func TestThreadNamesTheUsersOwnAddresses(t *testing.T) {
	db := testDB(t)
	if _, err := db.DB().Exec(`CREATE TABLE public.addresses (
		id BIGSERIAL PRIMARY KEY, pubkey TEXT, username TEXT, domain TEXT, active BOOLEAN DEFAULT TRUE,
		verified BOOLEAN DEFAULT TRUE, is_primary BOOLEAN, nip05_active BOOLEAN, display_name TEXT,
		created_at TIMESTAMPTZ DEFAULT now(), updated_at TIMESTAMPTZ DEFAULT now(),
		expires_at TIMESTAMPTZ, grace_period_ends TIMESTAMPTZ, ban_reason TEXT);
		INSERT INTO public.addresses (pubkey, username, domain) VALUES ('` + alicePK + `', 'alias', 'cloistr.xyz')`); err != nil {
		t.Fatal(err)
	}
	e := insertTestEmail(t, db, alicePK, "<own@n.test>", "", "bob@n.test", "alias@cloistr.xyz", "received", "")
	handler := NewEmailHandler(email.NewService(nil, nil, nil, db, zap.NewNop()), zap.NewNop())
	w := callGetThread(handler, alicePK, *e.ThreadID, true)
	if !strings.Contains(w.Body.String(), `"own_addresses":["alias@cloistr.xyz"]`) {
		t.Errorf("own addresses missing: %s", w.Body.String())
	}
}

// TestStrangerPeekDoesNotMarkRead verifies that ?peek=1 returns the thread
// without marking received messages read (R26).
func TestStrangerPeekDoesNotMarkRead(t *testing.T) {
	db := strangerTestDB(t)
	svc := email.NewService(nil, nil, nil, db, zap.NewNop())
	handler := NewEmailHandler(svc, zap.NewNop())

	user := strangerTestUser2
	e := insertTestEmail(t, db, user, "<peek@thread.test>", "", "alice@test.com", user, "received", "")
	threadID := *e.ThreadID

	// Peek: must not mark read.
	w1 := callGetThread(handler, user, threadID, true /* peek */)
	if w1.Code != http.StatusOK {
		t.Fatalf("peek: code=%d", w1.Code)
	}

	// Confirm message is still unread.
	got, err := db.GetEmail(context.Background(), e.ID)
	if err != nil {
		t.Fatalf("GetEmail: %v", err)
	}
	if got.ReadAt != nil {
		t.Errorf("peek marked the message read; want read_at=nil")
	}

	// Non-peek read must mark it.
	w2 := callGetThread(handler, user, threadID, false /* not peek */)
	if w2.Code != http.StatusOK {
		t.Fatalf("read: code=%d", w2.Code)
	}
	got2, err := db.GetEmail(context.Background(), e.ID)
	if err != nil {
		t.Fatalf("GetEmail after read: %v", err)
	}
	if got2.ReadAt == nil {
		t.Errorf("non-peek did not mark message read")
	}
}
