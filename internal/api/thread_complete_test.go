package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"go.uber.org/zap"
)

func ptr(s string) *string { return &s }

func threadHandler(t *testing.T) (*EmailHandler, *storage.PostgreSQL) {
	db := strangerTestDB(t)
	return NewEmailHandler(email.NewService(nil, nil, nil, db, zap.NewNop()), zap.NewNop()), db
}

func store(t *testing.T, db *storage.PostgreSQL, e storage.Email) *storage.Email {
	t.Helper()
	e.MailboxPubkey = strangerTestUser
	if e.FromAddress == "" {
		e.FromAddress = "bob@thread.test"
	}
	if e.ToAddress == "" {
		e.ToAddress = "alice@thread.test"
	}
	if err := db.CreateEmail(context.Background(), &e); err != nil {
		t.Fatalf("store: %v", err)
	}
	return &e
}

func getThread(t *testing.T, h *EmailHandler, id string) []ThreadMessageResponse {
	t.Helper()
	w := callGetThread(h, strangerTestUser, id, true)
	var resp GetThreadResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
		t.Fatalf("GET thread: %d %s", w.Code, w.Body)
	}
	return resp.Messages
}

// list calls GET /api/v2/email with a query and returns the message ids shown.
func list(t *testing.T, h *EmailHandler, query string) (ids []string, raw string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v2/email?"+query, nil)
	req = req.WithContext(context.WithValue(req.Context(), contextKeyUserID, strangerTestUser))
	w := httptest.NewRecorder()
	h.ListEmailsV2(w, req)
	var resp struct {
		Emails, Threads []struct{ ID string }
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
		t.Fatalf("list %q: %d %s", query, w.Code, w.Body)
	}
	for _, e := range append(resp.Emails, resp.Threads...) {
		ids = append(ids, e.ID)
	}
	return ids, w.Body.String()
}

func TestConversationShowsEachMessageAsTheMessagePageDoes(t *testing.T) {
	h, db := threadHandler(t)
	envelope, err := os.ReadFile("../encryption/testdata/browser_encrypted_body.json")
	if err != nil {
		t.Fatal(err)
	}
	first := store(t, db, storage.Email{
		MessageID: ptr("<a@t>"), Direction: "sent", FromAddress: "alice@thread.test", ToAddress: "bob@thread.test",
		ToList: ptr("bob@thread.test, carol@thread.test"), CC: ptr("dan@thread.test,erin@thread.test"),
		Body: "hi", SenderCheck: ptr("failed"),
	})
	html := store(t, db, storage.Email{MessageID: ptr("<b@t>"), InReplyTo: ptr("<a@t>"), Direction: "received", Body: "plain", HTMLBody: ptr("<p>rich</p>")})
	store(t, db, storage.Email{MessageID: ptr("<c@t>"), InReplyTo: ptr("<b@t>"), Direction: "received",
		Body: strings.TrimSpace(string(envelope)), IsEncrypted: true, EncryptionMode: ptr("client")})
	// Stored before received encrypted mail was recognised.
	store(t, db, storage.Email{MessageID: ptr("<d@t>"), InReplyTo: ptr("<c@t>"), Direction: "received", Body: string(envelope)})
	for _, a := range []storage.Attachment{{Filename: "kept.pdf", BlossomSHA256: ptr(strings.Repeat("a", 64))}, {Filename: "lost.pdf"}} {
		a.EmailID = html.ID
		if err := db.CreateAttachment(context.Background(), &a); err != nil {
			t.Fatal(err)
		}
	}

	m := getThread(t, h, *first.ThreadID)
	if len(m) != 4 {
		t.Fatalf("%d messages, want 4", len(m))
	}
	if !reflect.DeepEqual(m[0].To, []string{"bob@thread.test", "carol@thread.test"}) || !reflect.DeepEqual(m[0].CC, []string{"dan@thread.test", "erin@thread.test"}) {
		t.Errorf("recipients not split: to %q cc %q", m[0].To, m[0].CC)
	}
	if m[0].SenderCheck != "" {
		t.Errorf("own message carries a sender check: %q", m[0].SenderCheck)
	}
	if m[1].HTMLBody != "<p>rich</p>" || m[1].Body != "plain" {
		t.Errorf("formatted version missing: %+v", m[1])
	}
	if len(m[1].Attachments) != 2 || m[1].Attachments[0].AttachmentID == "" || m[1].Attachments[0].Missing || !m[1].Attachments[1].Missing {
		t.Errorf("attachments wrong: %+v", m[1].Attachments)
	}
	for _, e := range m[2:] {
		if !e.IsEncrypted || !e.RequiresClientDecryption || e.EncryptedBody != strings.TrimSpace(string(envelope)) || e.Body != "" {
			t.Errorf("%s: encrypted message not left to the browser: encrypted=%v client=%v body=%.30q", e.MessageID, e.IsEncrypted, e.RequiresClientDecryption, e.Body)
		}
	}
}

// Every filter gives the same answer grouped by conversation as it does flat.
func TestConversationListAppliesTheListFilters(t *testing.T) {
	h, db := threadHandler(t)
	plain := store(t, db, storage.Email{MessageID: ptr("<p@t>"), Direction: "received", Subject: "lunch", Body: "soup"})
	special := store(t, db, storage.Email{MessageID: ptr("<s@t>"), Direction: "received", Subject: "invoice", Body: "pay",
		FromAddress: "shop@store.test", ToList: ptr("alice@thread.test, team@thread.test"), Labels: []string{`\Starred`, "work"}})
	if err := db.CreateAttachment(context.Background(), &storage.Attachment{EmailID: special.ID, Filename: "i.pdf"}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkEmailAsRead(context.Background(), plain.ID); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"search=invoice", "label=work", "unread=true", "starred=true", "has_attachment=true", "from=shop@store.test"} {
		for _, group := range []string{"", "&group=thread"} {
			ids, _ := list(t, h, "folder=INBOX&"+q+group)
			if !reflect.DeepEqual(ids, []string{special.ID}) {
				t.Errorf("%s%s: got %d results %v, want only the invoice", q, group, len(ids), ids)
			}
		}
	}
	if ids, _ := list(t, h, "folder=INBOX&group=thread&after=2099-01-01"); len(ids) != 0 {
		t.Errorf("after= ignored: %v", ids)
	}
	// The user's own rules can match on the recipient, so the row carries it.
	if _, raw := list(t, h, "folder=INBOX&group=thread&search=invoice"); !strings.Contains(raw, `"to":"alice@thread.test, team@thread.test"`) {
		t.Errorf("conversation row has no recipients: %s", raw)
	}
}

func TestParseAddressArray(t *testing.T) {
	for in, want := range map[string][]string{
		"":                                 {},
		"a@x.test":                         {"a@x.test"},
		"a@x.test, b@x.test":               {"a@x.test", "b@x.test"},
		`"Doe, Jane" <j@x.test>, b@x.test`: {`"Doe, Jane" <j@x.test>`, "b@x.test"},
		"not an address, b@x.test":         {"not an address", "b@x.test"},
	} {
		if got := parseAddressArray(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	if bareAddress(`"Bob" <Bob@X.test>`) != bareAddress("bob@x.test") {
		t.Error("a display name makes the same person look new")
	}
}

// The page works out unread state and reply recipients from these.
func TestConversationTellsDirectionAndWhatOpeningMarkedRead(t *testing.T) {
	h, db := threadHandler(t)
	in := store(t, db, storage.Email{MessageID: ptr("<r@t>"), Direction: "received", Body: "hi"})
	store(t, db, storage.Email{MessageID: ptr("<q@t>"), InReplyTo: ptr("<r@t>"), Direction: "sent", Body: "yes"})
	if m := getThread(t, h, *in.ThreadID); m[0].Direction != "received" || m[1].Direction != "sent" || m[0].ReadAt != "" {
		t.Fatalf("peek: %q %q read_at=%q", m[0].Direction, m[1].Direction, m[0].ReadAt)
	}
	w := callGetThread(h, strangerTestUser, *in.ThreadID, false)
	var opened GetThreadResponse
	if err := json.Unmarshal(w.Body.Bytes(), &opened); err != nil {
		t.Fatal(err)
	}
	if opened.Messages[0].ReadAt == "" || opened.Messages[1].ReadAt != "" {
		t.Errorf("opening: received read_at=%q, own read_at=%q; want only the received one set", opened.Messages[0].ReadAt, opened.Messages[1].ReadAt)
	}
}
