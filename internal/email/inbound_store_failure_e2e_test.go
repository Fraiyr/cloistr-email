package email

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// An accepted message must be stored. These tests drive HandleMessage, whose
// error is what makes the SMTP server answer "try again later" instead of
// "accepted", against a real database.
//
// Needs a Postgres; see internal/testdb.

type inboundFixture struct {
	db   *storage.PostgreSQL
	proc *InboundProcessor
}

func newInboundFixture(t *testing.T) *inboundFixture {
	t.Helper()
	return newInboundFixtureLogging(t, zap.NewNop())
}

func newInboundFixtureLogging(t *testing.T, logger *zap.Logger) *inboundFixture {
	t.Helper()
	dbURL := testdb.Fresh(t)
	db, err := storage.NewPostgres(dbURL, logger)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// The addresses table belongs to cloistr-me; a throwaway database has none.
	if _, err := db.DB().Exec(`CREATE TABLE IF NOT EXISTS public.addresses (
		id BIGSERIAL PRIMARY KEY,
		pubkey TEXT NOT NULL, username TEXT NOT NULL, domain TEXT NOT NULL,
		active BOOLEAN NOT NULL DEFAULT TRUE, verified BOOLEAN NOT NULL DEFAULT TRUE,
		is_primary BOOLEAN, nip05_active BOOLEAN, display_name TEXT,
		created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
		expires_at TIMESTAMPTZ, grace_period_ends TIMESTAMPTZ, ban_reason TEXT)`); err != nil {
		t.Fatalf("addresses: %v", err)
	}
	return &inboundFixture{db: db, proc: NewInboundProcessor(db, nil, logger)}
}

// user creates a mailbox owner and returns their pubkey and address.
func (f *inboundFixture) user(t *testing.T) (pubkey, address string) {
	t.Helper()
	pubkey, _ = nostr.GetPublicKey(nostr.GeneratePrivateKey())
	name := "u" + pubkey[:12]
	if _, err := f.db.DB().Exec(`INSERT INTO public.addresses (pubkey, username, domain) VALUES ($1, $2, 'cloistr.xyz')`, pubkey, name); err != nil {
		t.Fatalf("insert address: %v", err)
	}
	return pubkey, name + "@cloistr.xyz"
}

func (f *inboundFixture) inbox(t *testing.T, pubkey string) []*storage.Email {
	t.Helper()
	got, _, err := f.db.ListEmails(context.Background(), pubkey, nil, storage.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	return got
}

func rawMail(to, extraHeaders, body string) []byte {
	return []byte("From: Sender <s@example.org>\r\nTo: " + to + "\r\nSubject: hello\r\n" +
		extraHeaders + "\r\n" + body)
}

func newMsgID() string { return "<" + nostr.GeneratePrivateKey()[:20] + "@example.org>" }

func TestInboundWindows1252BodyIsStoredReadable(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	// 0x92 is a curly apostrophe in windows-1252 and invalid on its own in UTF-8.
	data := rawMail(addr, "Message-ID: "+newMsgID()+"\r\nContent-Type: text/plain; charset=windows-1252\r\nContent-Transfer-Encoding: 8bit\r\n", "It\x92s caf\xe9")
	if err := f.proc.HandleMessage(context.Background(), "s@example.org", []string{addr}, data); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}
	got := f.inbox(t, pk)
	if len(got) != 1 || strings.TrimSpace(got[0].Body) != "It’s café" {
		t.Fatalf("stored %d messages, want one reading \"It’s café\": %+v", len(got), got)
	}
}

func TestInboundBytesPostgresRefusesAreCleanedNotLost(t *testing.T) {
	f := newInboundFixture(t)
	for name, body := range map[string]string{
		"invalid utf-8":   "bad \xff byte",
		"nul byte":        "nul \x00 byte",
		"unknown charset": "bad \xff byte",
	} {
		t.Run(name, func(t *testing.T) {
			pk, addr := f.user(t)
			charset := "utf-8"
			if name == "unknown charset" {
				charset = "x-made-up"
			}
			data := rawMail(addr, "Message-ID: "+newMsgID()+"\r\nContent-Type: text/plain; charset="+charset+"\r\n", body)
			if err := f.proc.HandleMessage(context.Background(), "s@example.org", []string{addr}, data); err != nil {
				t.Fatalf("HandleMessage: %v", err)
			}
			got := f.inbox(t, pk)
			if len(got) != 1 || !strings.Contains(got[0].Body, "byte") {
				t.Fatalf("stored %d messages, want 1", len(got))
			}
		})
	}
}

func TestInboundLongHeadersAreStoredWhole(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	var cc []string
	for i := range 40 {
		cc = append(cc, fmt.Sprintf("someone.number.%d@a-long-company-name.example", i))
	}
	msgID := "<" + strings.Repeat("m", 300) + nostr.GeneratePrivateKey()[:12] + "@example.org>"
	data := rawMail(addr, "Message-ID: "+msgID+"\r\nCc: "+strings.Join(cc, ",\r\n ")+"\r\n", "hi")
	if err := f.proc.HandleMessage(context.Background(), "s@example.org", []string{addr}, data); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}
	got := f.inbox(t, pk)
	if len(got) != 1 {
		t.Fatalf("stored %d messages, want 1", len(got))
	}
	if got[0].CC == nil || *got[0].CC != strings.Join(cc, ", ") {
		t.Fatalf("cc not stored whole: %v", got[0].CC)
	}
	if got[0].MessageID == nil || *got[0].MessageID != msgID {
		t.Fatalf("message id not stored whole")
	}
}

// A recipient that cannot be stored must make the sender retry, and the retry
// must not give the others a second copy.
func TestInboundStoreFailureIsReportedAndRetryDoesNotDuplicate(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	_, other := f.user(t)
	data := withPDF(addr+", "+other, newMsgID())
	down := errors.New("file server down")
	// The first recipient's upload works, the second's fails, twice.
	f.proc.SetAttachmentUploader(&scriptedUploader{errs: []error{nil, down, down}})

	for attempt := 1; attempt <= 2; attempt++ {
		err := f.proc.HandleMessage(context.Background(), "s@example.org", []string{addr, other}, data)
		if err == nil {
			t.Fatalf("attempt %d: a recipient was not stored but the message was accepted", attempt)
		}
		if isPermanent(err) {
			t.Fatalf("attempt %d: permanent error, the sender would not retry: %v", attempt, err)
		}
		if n := len(f.inbox(t, pk)); n != 1 {
			t.Fatalf("attempt %d: the good recipient has %d copies, want 1", attempt, n)
		}
	}
}

// The same message arriving twice (a sender that missed our reply, or two
// aliases of one mailbox) is already delivered, not a failure to retry.
func TestInboundRedeliveryIsAccepted(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	data := rawMail(addr, "Message-ID: "+newMsgID()+"\r\n", "hi")
	for attempt := 1; attempt <= 2; attempt++ {
		if err := f.proc.HandleMessage(context.Background(), "s@example.org", []string{addr}, data); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	if n := len(f.inbox(t, pk)); n != 1 {
		t.Fatalf("%d copies, want 1", n)
	}
}
