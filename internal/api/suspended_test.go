package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

// An account suspended while a message of it waits: nothing goes out any more,
// the sender is told why, and no mail server is blamed for it.
func TestASuspendedAccountSendsNothing(t *testing.T) {
	db := trashTestDBCustom(t, trashUser)
	smtp, err := transport.NewSMTPTransport(&transport.SMTPConfig{Host: "127.0.0.1", Port: relayRefusing(t)}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	mgr := transport.NewManager(zap.NewNop())
	mgr.RegisterTransport(smtp)
	var suspended, unknown atomic.Bool
	ids := identity.NewService(oneAddress{
		a: &identity.UnifiedAddress{Npub: trashUser, LocalPart: "me", Email: "me@cloistr.xyz", Verified: true},
		suspended: func() (bool, error) {
			if unknown.Load() {
				return false, errors.New("no database")
			}
			return suspended.Load(), nil
		},
	}, nil, zap.NewNop())
	svc := email.NewService(ids, mgr, db, zap.NewNop())
	queue := transport.NewOutboundQueue(db.DB(), zap.NewNop())
	queue.OnGivenUp(svc.TellGivenUp)
	var blamed atomic.Int32
	queue.OnRefused(func(context.Context, *transport.QueuedMessage, string, error) { blamed.Add(1) })
	svc.WithQueue(queue)
	h := NewEmailHandler(svc, zap.NewNop())
	call := func(f http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v2/email/send", strings.NewReader(body))
		w := httptest.NewRecorder()
		f(w, req.WithContext(context.WithValue(req.Context(), contextKeyUserID, trashUser)))
		return w
	}
	const letter = `{"to":["busy@example.org"],"subject":"Lunch","body":"secret","encryption_mode":"none"}`
	exec := func(q string) {
		t.Helper()
		if _, err := db.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// Stopping the queue may close the test's one connection: the next needs this too.
	exec(`DO $$ BEGIN EXECUTE 'ALTER DATABASE ' || quote_ident(current_database()) || ' SET search_path = email, public'; END $$`)
	var tried atomic.Int32
	work := func(until string) {
		t.Helper()
		exec(`UPDATE outbound_queue SET next_attempt = NOW()`)
		ctx, stop := context.WithCancel(t.Context())
		over := make(chan struct{})
		go func() {
			defer close(over)
			queue.Run(ctx, svc.SendWaiting(func(ctx context.Context, m *transport.QueuedMessage) []transport.NotDelivered {
				tried.Add(1)
				return smtp.SendQueued(ctx, m)
			}))
		}()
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

	if w := call(h.SendEmailV2, http.MethodPost, letter); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	work("status = 'waiting' AND attempts = 2")
	if tried.Load() != 1 {
		t.Fatalf("an active account's message was tried %d times", tried.Load())
	}

	// Nobody can tell: not sent, and still waiting.
	unknown.Store(true)
	work("status = 'waiting' AND attempts = 3")
	if w := call(h.SendEmailV2, http.MethodPost, letter); w.Code != http.StatusInternalServerError {
		t.Errorf("sent without knowing: %d %s", w.Code, w.Body)
	}

	unknown.Store(false)
	suspended.Store(true)
	w := call(h.SendEmailV2, http.MethodPost, letter)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "This account is suspended, so it cannot send.") || !strings.Contains(w.Body.String(), "ACCOUNT_SUSPENDED") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	work("status = 'failed' AND length(raw_message) = 0")
	work("metadata->'told' IS NOT NULL")
	if tried.Load() != 1 || blamed.Load() != 0 {
		t.Errorf("tried %d times, want 1; counted against the recipient's server %d times, want 0", tried.Load(), blamed.Load())
	}
	var id, body string
	if err := db.DB().QueryRow(`SELECT id, body FROM emails WHERE direction = 'received'`).Scan(&id, &body); err != nil ||
		!strings.Contains(body, "busy@example.org: your account is suspended, so it cannot send.") {
		t.Fatalf("the notice: %v\n%s", err, body)
	}
	if got, err := svc.GetEmail(t.Context(), trashUser, id); err != nil || got == nil {
		out, _ := json.Marshal(got)
		t.Errorf("a suspended account reads its mail: %s, %v", out, err)
	}
}
