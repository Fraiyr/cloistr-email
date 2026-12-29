package email

import (
	"context"
	"os"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// TestE2EOpeningMailSavesRead pins what the Inbox shows after a message is
// opened: the row in the database is read, so a reload, the list and the
// unread badge all agree. The page's own response is not enough; it used to
// say "read" while the row stayed unread.
//
//	Run with: DATABASE_URL='postgres://...?sslmode=disable&search_path=email,public' \
//	  go test ./internal/email/ -run OpeningMail -v
func TestE2EOpeningMailSavesRead(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("set DATABASE_URL to run the e2e open-marks-read test")
	}
	logger := zap.NewNop()
	ctx := context.Background()

	db, err := storage.NewPostgres(dbURL, logger)
	if err != nil {
		t.Fatalf("connect db: %v", err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	me, _ := nostr.GetPublicKey(nostr.GeneratePrivateKey())
	if _, err := db.EnsureMailbox(ctx, me); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}
	idSvc := identity.NewService(
		staticAddressStore{&identity.UnifiedAddress{Npub: me, LocalPart: "reader", Email: "reader@cloistr.xyz", Verified: true}},
		nopResolver{},
		logger,
	)
	svc := NewService(idSvc, nil, nil, db, logger)

	mk := func(subject string) *storage.Email {
		e := &storage.Email{
			MailboxPubkey: me,
			FromAddress:   "sender@example.org",
			ToAddress:     "reader@cloistr.xyz",
			Subject:       subject,
			Body:          "body of " + subject,
			Direction:     "received",
			Folder:        "INBOX",
			Status:        "active",
		}
		if err := db.CreateEmail(ctx, e); err != nil {
			t.Fatalf("create email: %v", err)
		}
		return e
	}
	opened := mk("opened")
	peeked := mk("peeked")

	if n, _ := svc.UnreadInboxCount(ctx, me); n != 2 {
		t.Fatalf("before opening: unread = %d, want 2", n)
	}

	res, err := svc.GetEmail(ctx, me, opened.ID)
	if err != nil {
		t.Fatalf("GetEmail: %v", err)
	}
	if res.ReadAt == nil {
		t.Fatal("GetEmail response: read_at not set")
	}
	row, err := db.GetEmail(ctx, opened.ID)
	if err != nil {
		t.Fatalf("reload row: %v", err)
	}
	if row.ReadAt == nil {
		t.Fatal("opening a received message did not save read_at; a reload shows it unread again")
	}
	if row.Body != opened.Body || row.Subject != opened.Subject {
		t.Fatalf("opening changed the stored message: subject %q body %q", row.Subject, row.Body)
	}

	// Opening again keeps the first read time.
	again, err := svc.GetEmail(ctx, me, opened.ID)
	if err != nil {
		t.Fatalf("GetEmail again: %v", err)
	}
	if again.ReadAt == nil || !again.ReadAt.Equal(*row.ReadAt) {
		t.Fatalf("second open: read_at = %v, want the saved %v", again.ReadAt, row.ReadAt)
	}

	// Peeking (the Inbox opening a protected subject) leaves it unread.
	if _, err := svc.PeekEmail(ctx, me, peeked.ID); err != nil {
		t.Fatalf("PeekEmail: %v", err)
	}
	prow, err := db.GetEmail(ctx, peeked.ID)
	if err != nil {
		t.Fatalf("reload peeked row: %v", err)
	}
	if prow.ReadAt != nil {
		t.Fatal("peeking marked the message read")
	}

	if n, _ := svc.UnreadInboxCount(ctx, me); n != 1 {
		t.Fatalf("after opening one: unread = %d, want 1", n)
	}
	unread := true
	list, _, err := db.ListEmails(ctx, me, &storage.EmailFilter{Folder: "INBOX", Unread: &unread}, storage.ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("list unread: %v", err)
	}
	if len(list) != 1 || list[0].ID != peeked.ID {
		t.Fatalf("unread list = %d rows, want only the peeked one", len(list))
	}
}
