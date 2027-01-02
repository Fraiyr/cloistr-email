package email

import (
	"context"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"github.com/nbd-wtf/go-nostr"
)

// serverAuthSpy is a blossom.AuthSigner that records whether it was called.
type serverAuthSpy struct {
	used bool
}

func (s *serverAuthSpy) SignAuth(_ context.Context, _ string, _ []string, _ time.Time) (*nostr.Event, error) {
	s.used = true
	return &nostr.Event{}, nil
}

func (s *serverAuthSpy) PublicKey() string { return "spy" }

// signedUpload builds a valid kind-24242 upload authorization for blob signed by sk.
func signedUpload(t *testing.T, sk string, blob []byte) *nostr.Event {
	t.Helper()
	signer, err := blossom.NewLocalAuthSigner(sk)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := signer.SignAuth(context.Background(), "upload", []string{blossom.BlobHash(blob)}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// TestUploadAuthFor: client-side mode must use the client's own auth token;
// none-mode must use the service key; unknown/removed modes must not upload.
func TestUploadAuthFor(t *testing.T) {
	sk := nostr.GeneratePrivateKey()
	blob := clientEnvelope(t)

	// Client mode: no sender auth → no upload.
	if _, ok := uploadAuthFor(encryption.ModeClientSide, nil, AttachmentInput{Data: blob}, blob); ok {
		t.Error("client mode without sender authorization must not upload")
	}

	// Client mode: sender auth provided → upload using the client signer.
	auth := signedUpload(t, sk, blob)
	signer, ok := uploadAuthFor(encryption.ModeClientSide, nil, AttachmentInput{Data: blob, UploadAuth: auth}, blob)
	if !ok {
		t.Fatal("client mode with sender authorization was not uploaded")
	}
	gotEv, err := signer.SignAuth(context.Background(), "upload", []string{blossom.BlobHash(blob)}, time.Now())
	if err != nil || gotEv.ID != auth.ID {
		t.Errorf("upload not authorized by the sender's own event: %v", err)
	}

	// None mode: the blob is sealed by the server; upload uses the service key.
	service := &serverAuthSpy{}
	if s, ok := uploadAuthFor(encryption.ModeNone, service, AttachmentInput{Data: blob}, blob); !ok || s != service {
		t.Error("none mode should use the service key")
	}
	if _, ok := uploadAuthFor(encryption.ModeNone, nil, AttachmentInput{Data: blob}, blob); ok {
		t.Error("none mode without service key must not upload")
	}
}

// TestCheckClientUploadAuth: valid auth is accepted; wrong pubkey or expired
// auth is rejected.
func TestCheckClientUploadAuth(t *testing.T) {
	sk := nostr.GeneratePrivateKey()
	pk, _ := nostr.GetPublicKey(sk)
	blob := clientEnvelope(t)
	now := time.Now()

	// Happy path: one attachment with a valid signed auth.
	err := checkClientUploadAuth(pk, []AttachmentInput{{Filename: "f", Data: blob, UploadAuth: signedUpload(t, sk, blob)}}, now)
	if err != nil {
		t.Fatalf("valid auth rejected: %v", err)
	}

	// No auth on the attachment: allowed (delivered by mail, not stored).
	if err := checkClientUploadAuth(pk, []AttachmentInput{{Filename: "g", Data: blob}}, now); err != nil {
		t.Fatalf("missing auth (no-store path) rejected: %v", err)
	}

	// Wrong pubkey: the auth is for sk but we claim otherPK.
	otherSK := nostr.GeneratePrivateKey()
	otherPK, _ := nostr.GetPublicKey(otherSK)
	if err := checkClientUploadAuth(otherPK, []AttachmentInput{{Data: blob, UploadAuth: signedUpload(t, sk, blob)}}, now); err == nil {
		t.Error("accepted auth signed by a different key")
	}

	// Expired (1 hour ago).
	old := signedUpload(t, sk, blob)
	old.CreatedAt = nostr.Timestamp(now.Add(-2 * time.Hour).Unix())
	if err := checkClientUploadAuth(pk, []AttachmentInput{{Data: blob, UploadAuth: old}}, now); err == nil {
		t.Error("accepted expired auth")
	}
}
