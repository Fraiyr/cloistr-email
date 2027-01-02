package email

import (
	"context"
	"database/sql"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
	_ "github.com/lib/pq"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// Needs a Postgres; see internal/testdb.

// staticAddressStore satisfies identity.AddressStore for a single verified sender.
type staticAddressStore struct{ addr *identity.UnifiedAddress }

func (s staticAddressStore) GetByNpub(ctx context.Context, npub string) (*identity.UnifiedAddress, error) {
	if npub == s.addr.Npub {
		return s.addr, nil
	}
	return nil, nil
}
func (s staticAddressStore) ListByNpub(ctx context.Context, npub string) ([]*identity.UnifiedAddress, error) {
	if npub == s.addr.Npub {
		return []*identity.UnifiedAddress{s.addr}, nil
	}
	return nil, nil
}
func (s staticAddressStore) GetByEmail(ctx context.Context, email string) (*identity.UnifiedAddress, error) {
	return s.addr, nil
}
func (s staticAddressStore) Create(ctx context.Context, addr *identity.UnifiedAddress) error {
	return nil
}
func (s staticAddressStore) Update(ctx context.Context, addr *identity.UnifiedAddress) error {
	return nil
}
func (s staticAddressStore) Suspended(context.Context, string) (bool, error) { return false, nil }
func (s staticAddressStore) LocalPartExists(ctx context.Context, localPart string) (bool, error) {
	return true, nil
}

type nopResolver struct{}

func (nopResolver) ResolvePubkey(ctx context.Context, email string) (string, error) { return "", nil }

// TestE2EListEmailsUnprovisionedUser guards the graceful-degradation fix:
// an authenticated npub with no users row (not yet provisioned by cloistr-me /
// the onboarding flow) must get an empty inbox, NOT a 500. Regression test for
// ListEmails returning `user not found` as an error.
func TestE2EListEmailsUnprovisionedUser(t *testing.T) {
	dbURL := testdb.Fresh(t)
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

	// ListEmails only touches s.db; the other deps are irrelevant here.
	svc := NewService(nil, nil, db, logger)

	// A fresh, never-provisioned pubkey: no users row exists for it.
	sk := nostr.GeneratePrivateKey()
	pub, err := nostr.GetPublicKey(sk)
	if err != nil {
		t.Fatalf("derive pubkey: %v", err)
	}

	emails, total, err := svc.ListEmails(ctx, pub, &storage.EmailFilter{Direction: "received"}, storage.ListOptions{Limit: 25})
	if err != nil {
		t.Fatalf("ListEmails for unprovisioned user should not error, got: %v", err)
	}
	if total != 0 {
		t.Fatalf("total = %d, want 0", total)
	}
	if len(emails) != 0 {
		t.Fatalf("len(emails) = %d, want 0", len(emails))
	}
}

// TestStoredServerModeRowReturnsAsCiphertext: rows stored with
// encryption_mode="server" are no longer decrypted by the server (the bunker
// integration is removed). GetEmail and GetThreadMessages must return the
// original ciphertext with RequiresClientDecryption=true and a non-empty
// EncryptedBody so the browser can open them. Body must never be empty when
// the stored ciphertext is non-empty.
func TestStoredServerModeRowReturnsAsCiphertext(t *testing.T) {
	dbURL := testdb.Fresh(t)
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
		staticAddressStore{&identity.UnifiedAddress{Npub: me, LocalPart: "x", Email: "x@cloistr.xyz", Verified: true}},
		nopResolver{}, logger,
	)
	svc := NewService(idSvc, nil, db, logger)

	const storedCiphertext = "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRob"
	serverMode := string(encryption.ModeServerSide)

	// Seed a row exactly as it was stored before the bunker integration was removed.
	rawDB, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Fatalf("raw open: %v", err)
	}
	defer func() { _ = rawDB.Close() }()

	e := &storage.Email{
		MailboxPubkey:  me,
		FromAddress:    "sender@example.org",
		ToAddress:      "x@cloistr.xyz",
		Subject:        "old server-mode message",
		Body:           storedCiphertext,
		IsEncrypted:    true,
		EncryptionMode: &serverMode,
		SenderNpub:     &me,
		Direction:      "received",
	}
	if err := db.CreateEmail(ctx, e); err != nil {
		t.Fatalf("create email: %v", err)
	}

	// GetEmail must return RequiresClientDecryption=true and the exact ciphertext.
	got, err := svc.GetEmail(ctx, me, e.ID)
	if err != nil {
		t.Fatalf("GetEmail: %v", err)
	}
	if !got.RequiresClientDecryption {
		t.Error("GetEmail: RequiresClientDecryption should be true for server-mode row")
	}
	if got.EncryptedBody != storedCiphertext {
		t.Errorf("GetEmail: EncryptedBody = %q, want %q", got.EncryptedBody, storedCiphertext)
	}
	if got.Body != "" {
		t.Errorf("GetEmail: Body = %q, want empty (server cannot decrypt)", got.Body)
	}

	// GetThreadMessages must return the same.
	if e.ThreadID == nil {
		t.Fatal("email has no thread ID after create")
	}
	msgs, err := svc.GetThreadMessages(ctx, me, *e.ThreadID, false)
	if err != nil {
		t.Fatalf("GetThreadMessages: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("GetThreadMessages: got %d messages, want 1", len(msgs))
	}
	msg := msgs[0]
	if !msg.RequiresClientDecryption {
		t.Error("GetThreadMessages: RequiresClientDecryption should be true for server-mode row")
	}
	if msg.EncryptedBody != storedCiphertext {
		t.Errorf("GetThreadMessages: EncryptedBody = %q, want %q", msg.EncryptedBody, storedCiphertext)
	}
	if msg.Body != "" {
		t.Errorf("GetThreadMessages: Body = %q, want empty (server cannot decrypt)", msg.Body)
	}
}
