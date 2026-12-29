package email

import (
	"context"
	"os"
	"testing"

	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
)

// TestE2EGetEmailCarriesThreadAndSenderCheck: opening one message returns
// its conversation id and its sender check, so the message page can link to
// the conversation and show the warning the conversation page shows.
//
//	Run with: DATABASE_URL='postgres://...?sslmode=disable&search_path=email,public' \
//	  go test ./internal/email/ -run ThreadAndSenderCheck -v
func TestE2EGetEmailCarriesThreadAndSenderCheck(t *testing.T) {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		t.Skip("set DATABASE_URL to run the e2e thread-fields test")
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

	failed := "failed"
	e := &storage.Email{
		MailboxPubkey: me,
		FromAddress:   "mallory@example.org",
		ToAddress:     "reader@cloistr.xyz",
		Subject:       "s",
		Body:          "b",
		Direction:     "received",
		SenderCheck:   &failed,
	}
	if err := db.CreateEmail(ctx, e); err != nil {
		t.Fatalf("create: %v", err)
	}
	res, err := svc.GetEmail(ctx, me, e.ID)
	if err != nil {
		t.Fatalf("GetEmail: %v", err)
	}
	if e.ThreadID == nil || res.ThreadID != *e.ThreadID {
		t.Errorf("ThreadID = %q, want the stored thread", res.ThreadID)
	}
	if res.SenderCheck != "failed" {
		t.Errorf("SenderCheck = %q, want failed", res.SenderCheck)
	}
}
