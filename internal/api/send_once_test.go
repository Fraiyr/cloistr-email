package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

type memLedger struct {
	mu    sync.Mutex
	m     map[string]string
	began map[string]time.Time
	down  bool
}

func (l *memLedger) Claim(_ context.Context, mailbox, id string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		return false, errors.New("redis is down")
	}
	if _, ok := l.m[mailbox+id]; ok {
		return false, nil
	}
	l.m[mailbox+id] = ""
	l.began[mailbox+id] = time.Now()
	return true, nil
}
func (l *memLedger) State(_ context.Context, mailbox, id string) ([]byte, time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	v, ok := l.m[mailbox+id]
	if !ok {
		return nil, time.Time{}, nil
	}
	if v == "" {
		return nil, l.began[mailbox+id], nil
	}
	return []byte(v), time.Time{}, nil
}
func (l *memLedger) Finish(ctx context.Context, mailbox, id string, answer []byte) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.m[mailbox+id] = string(answer)
	return nil
}
func (l *memLedger) Release(ctx context.Context, mailbox, id string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, mailbox+id)
	return nil
}

// countingTransport delivers nowhere and counts. during runs while a message is
// on its way.
type countingTransport struct {
	sent   int
	fail   bool
	during func(ctx context.Context)
}

func (c *countingTransport) Type() transport.TransportType                    { return "smtp" }
func (c *countingTransport) Health(context.Context) error                     { return nil }
func (c *countingTransport) CanDeliver(context.Context, string) (bool, error) { return true, nil }

func (c *countingTransport) Send(ctx context.Context, m *transport.Message) (*transport.DeliveryResult, error) {
	if c.during != nil {
		c.during(ctx)
	}
	if c.fail {
		return nil, errors.New("refused")
	}
	c.sent++
	return &transport.DeliveryResult{Success: true, MessageID: "<m1@x>", Recipients: []transport.RecipientResult{{Address: m.ToAddresses[0], Success: true}}}, nil
}

func TestAMessageIsSentOnce(t *testing.T) {
	db := trashTestDBCustom(t, trashUser)
	tr := &countingTransport{}
	mgr := transport.NewManager(zap.NewNop())
	mgr.RegisterTransport(tr)
	ids := identity.NewService(oneAddress{a: &identity.UnifiedAddress{Npub: trashUser, LocalPart: "me", Email: "me@cloistr.xyz", Verified: true}}, nil, zap.NewNop())
	ledger := &memLedger{m: map[string]string{}, began: map[string]time.Time{}}
	h := NewEmailHandler(email.NewService(ids, mgr, db, zap.NewNop()), zap.NewNop()).WithSendLedger(ledger)

	call := func(ctx context.Context, sendID string) *httptest.ResponseRecorder {
		body := `{"to":["bob@example.org"],"subject":"s","body":"b","encryption_mode":"none","send_id":"` + sendID + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v2/email/send", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.SendEmailV2(w, req.WithContext(context.WithValue(ctx, contextKeyUserID, trashUser)))
		return w
	}
	state := func(caller, sendID string) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v2/email/send/"+sendID, nil)
		req = mux.SetURLVars(req.WithContext(context.WithValue(req.Context(), contextKeyUserID, caller)), map[string]string{"id": sendID})
		w := httptest.NewRecorder()
		h.SendStateV2(w, req)
		return w.Body.String()
	}
	bg := context.Background()
	const a, b, c = "00000000-0000-4000-8000-00000000000a", "00000000-0000-4000-8000-00000000000b", "00000000-0000-4000-8000-00000000000c"

	// The page goes away in the middle; a repeat meanwhile is told to wait.
	gone, leave := context.WithCancel(bg)
	tr.during = func(ctx context.Context) {
		leave()
		if ctx.Err() != nil {
			t.Error("the send is cancelled with the request")
		}
		if w := call(bg, a); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "SEND_IN_PROGRESS") {
			t.Errorf("repeat during the send: %d %s", w.Code, w.Body)
		}
		if s := state(trashUser, a); !strings.Contains(s, `"pending"`) {
			t.Errorf("state during the send: %s", s)
		}
	}
	first := call(gone, a)
	tr.during = nil
	if first.Code != http.StatusOK || tr.sent != 1 {
		t.Fatalf("first: %d %s; %d sent", first.Code, first.Body, tr.sent)
	}
	again := call(bg, a)
	if again.Code != http.StatusOK || strings.TrimSpace(again.Body.String()) != strings.TrimSpace(first.Body.String()) || tr.sent != 1 {
		t.Errorf("repeat: %d %s; %d sent; want the first answer", again.Code, again.Body, tr.sent)
	}
	if s := state(trashUser, a); !strings.Contains(s, `"sent"`) || !strings.Contains(s, "m1@x") {
		t.Errorf("state afterwards: %s", s)
	}
	if s := state(trashUser2, a); !strings.Contains(s, `"none"`) {
		t.Errorf("another account sees it: %s", s)
	}

	// A failure can be tried again with the same id.
	tr.fail = true
	if w := call(bg, b); w.Code < 400 {
		t.Errorf("failed send answered %d", w.Code)
	}
	tr.fail = false
	if s := state(trashUser, b); !strings.Contains(s, `"none"`) {
		t.Errorf("state after a failure: %s", s)
	}
	if w := call(bg, b); w.Code != http.StatusOK || tr.sent != 2 {
		t.Errorf("second try: %d; %d sent, want 2", w.Code, tr.sent)
	}

	// The time of the send runs out: how it ended is recorded all the same.
	const e, f = "00000000-0000-4000-8000-00000000000e", "00000000-0000-4000-8000-00000000000f"
	h.sendTime = time.Second
	tr.during = func(context.Context) { time.Sleep(h.sendTime + 100*time.Millisecond) }
	tr.fail = true
	call(bg, e)
	if s := state(trashUser, e); !strings.Contains(s, `"none"`) {
		t.Errorf("failed when its time was over: %s", s)
	}
	tr.fail = false
	call(bg, f)
	if s := state(trashUser, f); !strings.Contains(s, `"sent"`) {
		t.Errorf("went out when its time was over: %s", s)
	}
	h.sendTime, tr.during, tr.sent = sendTime, nil, 2

	// The server was stopped in the middle: nobody will ever record an answer.
	const d = "00000000-0000-4000-8000-00000000000d"
	if _, err := ledger.Claim(bg, trashUser, d); err != nil {
		t.Fatal(err)
	}
	ledger.began[trashUser+d] = time.Now().Add(-sendTime)
	if s := state(trashUser, d); !strings.Contains(s, `"pending"`) {
		t.Errorf("state while it may still run: %s", s)
	}
	ledger.began[trashUser+d] = time.Now().Add(-sendTime - 61*time.Second)
	if s := state(trashUser, d); !strings.Contains(s, `"unknown"`) {
		t.Errorf("state of a send that cannot be running any more: %s", s)
	}
	if w := call(bg, d); w.Code != http.StatusConflict || tr.sent != 2 {
		t.Errorf("a send nobody can vouch for was repeated by itself: %d; %d sent", w.Code, tr.sent)
	}

	// Without the ledger nobody can tell, so nothing is sent.
	ledger.down = true
	if w := call(bg, c); w.Code != http.StatusServiceUnavailable || tr.sent != 2 {
		t.Errorf("ledger down: %d; %d sent", w.Code, tr.sent)
	}
	ledger.down = false
	if w := call(bg, "nonsense"); w.Code != http.StatusBadRequest {
		t.Errorf("bad id: %d", w.Code)
	}
	if w := call(bg, ""); w.Code != http.StatusOK || tr.sent != 3 {
		t.Errorf("older page without an id: %d; %d sent", w.Code, tr.sent)
	}
}

// A page from before encryption on our server was taken out may still ask for it.
func TestServerModeIsRefusedAndNothingIsSent(t *testing.T) {
	tr := &countingTransport{}
	mgr := transport.NewManager(zap.NewNop())
	mgr.RegisterTransport(tr)
	h := NewEmailHandler(email.NewService(nil, mgr, nil, zap.NewNop()), zap.NewNop())
	req := httptest.NewRequest(http.MethodPost, "/api/v2/email/send", strings.NewReader(`{"to":["bob@example.org"],"subject":"s","body":"b","encryption_mode":"server"}`))
	w := httptest.NewRecorder()
	h.SendEmailV2(w, req.WithContext(context.WithValue(req.Context(), contextKeyUserID, trashUser)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "SERVER_ENCRYPTION_REMOVED") || tr.sent != 0 {
		t.Errorf("status %d %s, %d sent; want 400 SERVER_ENCRYPTION_REMOVED and nothing sent", w.Code, w.Body, tr.sent)
	}
}
