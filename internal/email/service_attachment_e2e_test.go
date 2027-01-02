package email

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// mockBlossomStore is a minimal in-process Blossom server for the e2e test:
// PUT /upload stores by sha256, GET /<hash> returns the blob. Auth is accepted
// without validation (the blossom package has its own auth tests).
type mockBlossomStore struct {
	mu    sync.Mutex
	blobs map[string][]byte
}

func (m *mockBlossomStore) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		h := hex.EncodeToString(sum[:])
		m.mu.Lock()
		m.blobs[h] = body
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		h := strings.TrimPrefix(r.URL.Path, "/")
		m.mu.Lock()
		b, ok := m.blobs[h]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	})
	return mux
}

// TestE2EAttachmentBlossomRoundTrip: an unencrypted-mode attachment is sealed
// under the service KEK before upload, stored as opaque bytes on Blossom, and
// retrieved without loss through GetAttachment. The raw blob on Blossom must
// never be the plaintext.
func TestE2EAttachmentBlossomRoundTrip(t *testing.T) {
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

	sk := nostr.GeneratePrivateKey()
	pub, err := nostr.GetPublicKey(sk)
	if err != nil {
		t.Fatalf("pubkey: %v", err)
	}

	idSvc := identity.NewService(
		staticAddressStore{&identity.UnifiedAddress{Npub: pub, LocalPart: "alice", Email: "alice@cloistr.xyz", Verified: true}},
		nopResolver{}, logger,
	)

	mock := &mockBlossomStore{blobs: map[string][]byte{}}
	ts := httptest.NewServer(mock.handler())
	defer ts.Close()

	sealer := newTestSealer(t)
	svcKey := newServiceSigner(t)

	svc := NewService(idSvc, nil, db, logger).
		WithBlossom([]blossom.Server{{URL: ts.URL, Priority: 0}}, 1).
		WithAttachmentSealing(sealer, svcKey)

	// Seed mailbox + a parent email row (attachments.email_id FK).
	if _, err := db.EnsureMailbox(ctx, pub); err != nil {
		t.Fatalf("ensure mailbox: %v", err)
	}
	noneMode := string(encryption.ModeNone)
	em := &storage.Email{
		MailboxPubkey: pub, FromAddress: "alice@cloistr.xyz", ToAddress: "bob@example.com",
		Subject: "with attachment", Body: "", IsEncrypted: false, EncryptionMode: &noneMode,
		SenderNpub: &pub, Direction: "sent", Folder: "Sent", Status: "active",
	}
	if err := db.CreateEmail(ctx, em); err != nil {
		t.Fatalf("create email: %v", err)
	}

	// Binary attachment payload (includes non-UTF8 bytes).
	payload := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0xff, 0x10}

	// Upload via the real service path (unencrypted mode: sealed under KEK).
	svc.uploadAttachments(ctx, pub, encryption.ModeNone, em.ID, []AttachmentInput{
		{Filename: "logo.png", ContentType: "image/png", Data: payload},
	})

	// 1. Attachment row persisted with a Blossom reference.
	atts, err := db.GetAttachmentsByEmail(ctx, em.ID)
	if err != nil {
		t.Fatalf("get attachments: %v", err)
	}
	if len(atts) != 1 {
		t.Fatalf("expected 1 attachment row, got %d", len(atts))
	}
	att := atts[0]
	if att.BlossomSHA256 == nil || *att.BlossomSHA256 == "" {
		t.Fatal("attachment row missing blossom_sha256")
	}
	if att.Filename != "logo.png" {
		t.Errorf("filename = %q", att.Filename)
	}

	// 2. The blob on Blossom is sealed (not plaintext).
	mock.mu.Lock()
	blob, ok := mock.blobs[*att.BlossomSHA256]
	mock.mu.Unlock()
	if !ok {
		t.Fatal("blob not found on blossom server")
	}
	if bytes.Equal(blob, payload) {
		t.Fatal("PLAINTEXT LEAK: attachment stored unencrypted on Blossom")
	}

	// 3. Full retrieval through the public Service API (download + unseal).
	ga, err := svc.GetAttachment(ctx, pub, em.ID, att.ID)
	if err != nil {
		t.Fatalf("GetAttachment: %v", err)
	}
	if ga.RequiresClientDecryption {
		t.Fatal("none-mode attachment should be unsealed by the server")
	}
	if ga.Filename != "logo.png" || ga.ContentType != "image/png" {
		t.Errorf("metadata mismatch: %q / %q", ga.Filename, ga.ContentType)
	}
	if !bytes.Equal(ga.Data, payload) {
		t.Fatalf("GetAttachment round-trip mismatch:\n got:  %v\n want: %v", ga.Data, payload)
	}

	t.Logf("OK: %d-byte attachment sealed (%d-byte ciphertext) -> Blossom -> GetAttachment unsealed back equal", len(payload), len(blob))
}
