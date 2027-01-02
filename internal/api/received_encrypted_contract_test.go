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
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
)

// receivedFixture is the API's answer for a received encrypted message. The
// page's reply and forward tests open exactly this file, so the two sides
// cannot disagree about what marks a message as encrypted.
const receivedFixture = "../../ui/src/routes/__fixtures__/received-encrypted.json"

type oneAddress struct {
	identity.AddressStore
	a         *identity.UnifiedAddress
	suspended func() (bool, error) // nil: never
}

func (o oneAddress) Suspended(context.Context, string) (bool, error) {
	if o.suspended == nil {
		return false, nil
	}
	return o.suspended()
}

func (o oneAddress) GetByNpub(context.Context, string) (*identity.UnifiedAddress, error) {
	return o.a, nil
}
func (o oneAddress) ListByNpub(context.Context, string) ([]*identity.UnifiedAddress, error) {
	return []*identity.UnifiedAddress{o.a}, nil
}

// Sent by our own transport, received by our own inbound, read from our API.
// Also the same message stored before it was recognised on receipt.
// UPDATE_FIXTURE=1 rewrites the file.
func TestReceivedEncryptedMailContract(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.DB().Exec(`CREATE TABLE public.addresses (
		id BIGSERIAL PRIMARY KEY, pubkey TEXT, username TEXT, domain TEXT, active BOOLEAN DEFAULT TRUE, verified BOOLEAN DEFAULT TRUE,
		is_primary BOOLEAN, nip05_active BOOLEAN, display_name TEXT, created_at TIMESTAMPTZ DEFAULT now(), updated_at TIMESTAMPTZ DEFAULT now(),
		expires_at TIMESTAMPTZ, grace_period_ends TIMESTAMPTZ, ban_reason TEXT);
		INSERT INTO public.addresses (pubkey, username, domain) VALUES ('` + alicePK + `', 'alice', 'cloistr.xyz')`); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile("../encryption/testdata/browser_encrypted_body.json")
	if err != nil {
		t.Fatal(err)
	}
	envelope := strings.TrimSpace(string(b))

	tr, err := transport.NewSMTPTransport(&transport.SMTPConfig{Host: "localhost", Port: 25}, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := tr.BuildRawEmail(ctx, &transport.Message{
		FromAddress: "bob@cloistr.xyz", ToAddresses: []string{"alice@cloistr.xyz"},
		Subject: email.EncryptedSubjectPlaceholder, Body: envelope, IsPreEncrypted: true, SenderPubkey: bobPK,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := email.NewInboundProcessor(db, nil, zap.NewNop()).HandleMessage(ctx, "bob@cloistr.xyz", []string{"alice@cloistr.xyz"}, raw); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateEmail(ctx, &storage.Email{MailboxPubkey: alicePK, FromAddress: "bob@cloistr.xyz", ToAddress: "alice@cloistr.xyz",
		Subject: email.EncryptedSubjectPlaceholder, Body: envelope + "\r\n", Direction: "received"}); err != nil {
		t.Fatal(err)
	}

	ids := identity.NewService(oneAddress{a: &identity.UnifiedAddress{Npub: alicePK, LocalPart: "alice", Email: "alice@cloistr.xyz", Verified: true}}, nil, zap.NewNop())
	h := NewEmailHandler(email.NewService(ids, nil, db, zap.NewNop()), zap.NewNop())
	rows, _, err := db.ListEmails(ctx, alicePK, nil, storage.ListOptions{Limit: 10})
	if err != nil || len(rows) != 2 {
		t.Fatalf("%d messages stored, %v", len(rows), err)
	}
	var answers []map[string]any
	for _, row := range rows {
		req := httptest.NewRequest(http.MethodGet, "/api/v2/email/"+row.ID, nil)
		req = mux.SetURLVars(req.WithContext(context.WithValue(req.Context(), contextKeyUserID, alicePK)), map[string]string{"id": row.ID})
		w := httptest.NewRecorder()
		h.GetEmailV2(w, req)
		var got map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("GET: %d %s", w.Code, w.Body)
		}
		// What differs from run to run.
		for k, v := range map[string]any{"id": "received-encrypted", "created_at": "2026-12-29T10:00:00Z", "read_at": "2026-12-29T10:05:00Z"} {
			got[k] = v
		}
		// message_id and thread_id are per message; sender_check exists only for
		// mail received since migration 015.
		for _, k := range []string{"message_id", "thread_id", "sender_check"} {
			delete(got, k)
		}
		answers = append(answers, got)
	}
	if !reflect.DeepEqual(answers[0], answers[1]) {
		t.Errorf("new and already stored mail are answered differently:\n%v\n%v", answers[0], answers[1])
	}
	if os.Getenv("UPDATE_FIXTURE") != "" {
		out, _ := json.MarshalIndent(answers[0], "", "  ")
		if err := os.WriteFile(receivedFixture, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var want map[string]any
	f, err := os.ReadFile(receivedFixture)
	if err != nil || json.Unmarshal(f, &want) != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if !reflect.DeepEqual(answers[0], want) {
		t.Errorf("the API's answer changed; the page's tests use the old one:\ngot  %v\nwant %v", answers[0], want)
	}
	if want["is_encrypted"] != true || want["requires_client_decryption"] != true || want["encrypted_body"] != envelope {
		t.Errorf("not marked as encrypted for the browser: %v", want)
	}
}
