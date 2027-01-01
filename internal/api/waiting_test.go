package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

// From "try again later" to the notice, on the real schema: what the sender is
// told at once, in Sent, and in the inbox when Mail gives up.
func TestAMessageThatHasToWait(t *testing.T) {
	db := trashTestDBCustom(t, trashUser)
	smtp, err := transport.NewSMTPTransport(&transport.SMTPConfig{Host: "127.0.0.1", Port: relayRefusing(t)}, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	mgr := transport.NewManager(zap.NewNop())
	mgr.RegisterTransport(smtp)
	ids := identity.NewService(oneAddress{a: &identity.UnifiedAddress{Npub: trashUser, LocalPart: "me", Email: "me@cloistr.xyz", Verified: true}}, nil, zap.NewNop())
	svc := email.NewService(ids, mgr, nil, db, zap.NewNop())
	h := NewEmailHandler(svc, zap.NewNop())
	call := func(f http.HandlerFunc, method, body, id string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v2/email/x", strings.NewReader(body))
		req = mux.SetURLVars(req.WithContext(context.WithValue(req.Context(), contextKeyUserID, trashUser)), map[string]string{"id": id})
		w := httptest.NewRecorder()
		f(w, req)
		return w
	}
	send := func(to string) *httptest.ResponseRecorder {
		return call(h.SendEmailV2, http.MethodPost, `{"to":[`+to+`],"subject":"Lunch","body":"secret","encryption_mode":"none"}`, "")
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	// Stopping the queue may close the test's one connection: the next needs this too.
	exec(`DO $$ BEGIN EXECUTE 'ALTER DATABASE ' || quote_ident(current_database()) || ' SET search_path = email, public'; END $$`)

	if w := send(`"busy@example.org"`); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Try again in about 15 minutes") {
		t.Fatalf("without a queue: %d %s", w.Code, w.Body)
	}
	queue := transport.NewOutboundQueue(db.DB(), zap.NewNop())
	queue.OnGivenUp(svc.TellGivenUp)
	svc.WithQueue(queue)
	// work lets the queue run until the query counts one row.
	work := func(until string) {
		t.Helper()
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() { defer close(over); queue.Run(ctx, smtp.SendQueued) }()
		n := 0
		for end := time.Now().Add(10 * time.Second); n != 1 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if err := db.DB().QueryRow("SELECT COUNT(*) FROM outbound_queue WHERE " + until).Scan(&n); err != nil {
				t.Fatal(err)
			}
		}
		if stop(); n != 1 {
			t.Errorf("never happened: %s", until)
		}
		<-over
	}

	// A final no is still told at once, and nothing is kept.
	if w := send(`"nobody@example.org"`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a final no: %d %s", w.Code, w.Body)
	}

	w := send(`"busy@example.org","bob@example.org","nobody@example.org"`)
	var sent SendEmailResponseV2
	if err := json.Unmarshal(w.Body.Bytes(), &sent); err != nil || w.Code != http.StatusOK || sent.Status != "sent" || sent.Error != "" || len(sent.RecipientResults) != 3 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for i, want := range []RecipientSendResult{
		{Email: "busy@example.org", Waiting: true, Error: "their mail server asked us to try again later"},
		{Email: "bob@example.org", Success: true},
		{Email: "nobody@example.org", Error: "their mail server refused it: 5.1.1 No such user"},
	} {
		if sent.RecipientResults[i] != want {
			t.Errorf("got %+v, want %+v", sent.RecipientResults[i], want)
		}
	}

	// Nobody has it yet: it is on its way all the same, and in Sent.
	w = send(`"busy@example.org"`)
	if err := json.Unmarshal(w.Body.Bytes(), &sent); err != nil || w.Code != http.StatusOK || sent.Status != "sent" || sent.MessageID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var id string
	if err := db.DB().QueryRow(`SELECT id FROM emails WHERE direction = 'sent' AND message_id = $1`, sent.MessageID).Scan(&id); err != nil {
		t.Fatal("not in Sent: ", err)
	}
	open := func() GetEmailResponseV2 {
		t.Helper()
		var got GetEmailResponseV2
		if w := call(h.GetEmailV2, http.MethodGet, "", id); json.Unmarshal(w.Body.Bytes(), &got) != nil || w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return got
	}
	if n := open().NotDelivered; len(n) != 1 || n[0].Email != "busy@example.org" || n[0].TryingUntil == "" {
		t.Errorf("in Sent: %+v", n)
	}
	if w := callGetThread(h, trashUser, open().ThreadID, true); !strings.Contains(w.Body.String(), `"trying_until"`) {
		t.Errorf("in the conversation: %s", w.Body)
	}

	// Two days later. Told twice, as two servers might: one notice.
	exec(`DELETE FROM outbound_queue WHERE message_id <> '` + sent.MessageID + `'`)
	exec(`UPDATE outbound_queue SET next_attempt = NOW(), created_at = NOW() - INTERVAL '49 hours'`)
	work("status = 'failed'")
	work("metadata->'told' IS NOT NULL")
	exec(`UPDATE outbound_queue SET metadata = metadata - 'told'`)
	work("metadata->'told' IS NOT NULL")

	if n := open().NotDelivered; len(n) != 1 || n[0].TryingUntil != "" || n[0].Error != "their mail server asked us to try again later, for two days" {
		t.Errorf("in Sent after giving up: %+v", n)
	}
	rows, err := db.DB().Query(`SELECT from_address, subject, body, folder, read_at IS NULL, thread_id::text FROM emails WHERE direction = 'received'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
		var from, subject, body, folder, thread string
		var unread bool
		if err := rows.Scan(&from, &subject, &body, &folder, &unread, &thread); err != nil {
			t.Fatal(err)
		}
		if from != "mailer-daemon@cloistr.xyz" || subject != "Not delivered: Lunch" || folder != "INBOX" || !unread ||
			!strings.Contains(body, "busy@example.org: their mail server asked us to try again later, for two days.") || strings.Contains(body, "secret") {
			t.Errorf("%s %s %s %v\n%s", from, subject, folder, unread, body)
		}
	}
	if n != 1 {
		t.Errorf("%d notices", n)
	}
	var kept int
	if err := db.DB().QueryRow(`SELECT length(raw_message) FROM outbound_queue`).Scan(&kept); err != nil || kept != 0 {
		t.Errorf("%d bytes of the text are kept, %v", kept, err)
	}
}
