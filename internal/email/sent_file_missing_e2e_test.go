package email

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

// A message is delivered with its files before they are stored for Sent. When
// the file server will not take one, the sender is told, and Sent shows the file
// as missing: never "sent" with a file gone and no word.
func TestSentFileThatCannotBeStoredIsSaid(t *testing.T) {
	ctx := context.Background()
	f := newInboundFixtureLogging(t, zap.NewNop())
	pub, addr := f.user(t)
	sk := nostr.GeneratePrivateKey()

	var busyFor, asked atomic.Int32
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1) <= busyFor.Load() {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(files.Close)

	host, port := chattyServer(t)
	out, err := transport.NewSMTPTransport(&transport.SMTPConfig{Host: host, Port: port, Timeout: 5 * time.Second}, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	manager := transport.NewManager(zap.NewNop())
	manager.RegisterTransport(out)
	serviceKey, err := blossom.NewLocalAuthSigner(nostr.GeneratePrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	enc := encryption.NewEncryptionService(localSignerStore{&localNIP44Signer{sk: sk, pubkey: pub}}, zap.NewNop())
	ids := identity.NewService(staticAddressStore{&identity.UnifiedAddress{Npub: pub, LocalPart: strings.Split(addr, "@")[0], Email: addr, Verified: true}}, nopResolver{}, zap.NewNop())
	svc := NewService(ids, manager, enc, f.db, zap.NewNop()).
		WithBlossom([]blossom.Server{{URL: files.URL}}, 1).WithAttachmentSealing(newTestSealer(t), serviceKey)

	onlyFile := func(emailID string) *storage.Attachment {
		t.Helper()
		atts, err := f.db.GetAttachmentsByEmail(ctx, emailID)
		if err != nil || len(atts) != 1 {
			t.Fatalf("files in Sent = %d (%v), want 1", len(atts), err)
		}
		return atts[0]
	}
	stored := func(a *storage.Attachment) bool { return a.BlossomSHA256 != nil && *a.BlossomSHA256 != "" }

	for name, tc := range map[string]struct {
		busyFor, asked int32
		notKept        int
	}{
		"busy once: waits, and the file is there": {1, 2, 0},
		"busy for good: says so":                  {99, 3, 1},
	} {
		t.Run(name, func(t *testing.T) {
			busyFor.Store(tc.busyFor)
			asked.Store(0)
			res, err := svc.Send(ctx, &SendRequest{
				SenderNpub: pub, To: []string{"walter@friend.example"}, Subject: "s", Body: "b", EncryptionMode: encryption.ModeNone,
				Attachments: []AttachmentInput{{Filename: "plan.pdf", ContentType: "application/pdf", Data: []byte("PDF")}},
			})
			if err != nil || !res.Success {
				t.Fatalf("send: %v", err)
			}
			if res.FilesNotKept != tc.notKept || asked.Load() != tc.asked {
				t.Errorf("files not kept = %d, server asked %d times; want %d and %d", res.FilesNotKept, asked.Load(), tc.notKept, tc.asked)
			}
			if a := onlyFile(res.EmailID); a.Filename != "plan.pdf" || stored(a) != (tc.notKept == 0) {
				t.Errorf("Sent shows %q, stored %v", a.Filename, stored(a))
			}

			// An encrypted message: the file is stored under the sender's own key.
			sealed := clientEnvelope(t)
			asked.Store(0)
			n := svc.uploadAttachments(ctx, pub, encryption.ModeClientSide, res.EmailID, []AttachmentInput{{Filename: "encrypted-attachment", Data: sealed, UploadAuth: signedUpload(t, sk, sealed)}})
			if n != tc.notKept || asked.Load() != tc.asked {
				t.Errorf("encrypted: files not kept = %d, server asked %d times; want %d and %d", n, asked.Load(), tc.notKept, tc.asked)
			}
		})
	}

	// The time of the send ran out: the file is still named as missing.
	busyFor.Store(0)
	res, err := svc.Send(ctx, &SendRequest{SenderNpub: pub, To: []string{"walter@friend.example"}, Subject: "s", Body: "b", EncryptionMode: encryption.ModeNone})
	if err != nil {
		t.Fatal(err)
	}
	over, cancel := context.WithCancel(ctx)
	cancel()
	if n := svc.uploadAttachments(over, pub, encryption.ModeNone, res.EmailID, []AttachmentInput{{Filename: "late.pdf", Data: []byte("PDF")}}); n != 1 {
		t.Errorf("files not kept = %d after the time ran out, want 1", n)
	}
	if a := onlyFile(res.EmailID); a.Filename != "late.pdf" || stored(a) {
		t.Errorf("Sent shows %q, stored %v", a.Filename, stored(a))
	}

	// The database refuses the whole copy: the message is out, and that is said.
	if _, err := f.db.DB().ExecContext(ctx, `ALTER TABLE emails ADD CONSTRAINT no_sent CHECK (subject <> 'refused')`); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Send(ctx, &SendRequest{SenderNpub: pub, To: []string{"walter@friend.example"}, Subject: "refused", Body: "b", EncryptionMode: encryption.ModeNone})
	if err != nil || !res.Success || !res.SentCopyMissing {
		t.Errorf("send without a copy: err %v, result %+v; want success and SentCopyMissing", err, res)
	}
}
