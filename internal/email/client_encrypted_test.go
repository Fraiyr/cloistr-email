package email

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"go.uber.org/zap"
)

// bodyEnvelope is a body exactly as the browser encrypts it.
func bodyEnvelope(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../encryption/testdata/browser_encrypted_body.json")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func envelopeSender(t *testing.T) string {
	t.Helper()
	s, ok := encryption.BodySender(bodyEnvelope(t))
	if !ok {
		t.Fatal("fixture is not an envelope")
	}
	return s
}

// sentRaw is what our own sender puts on the wire for a client-encrypted mail.
func sentRaw(t *testing.T, to, body string, atts ...transport.Attachment) []byte {
	t.Helper()
	tr, err := transport.NewSMTPTransport(&transport.SMTPConfig{Host: "localhost", Port: 25}, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := tr.BuildRawEmail(context.Background(), &transport.Message{
		FromAddress: "alice@cloistr.xyz", ToAddresses: []string{to}, Subject: EncryptedSubjectPlaceholder,
		Body: body, IsPreEncrypted: true, SenderPubkey: envelopeSender(t), Attachments: atts,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestReceiverRecognisesOurSendersEncryptedMail(t *testing.T) {
	p := NewInboundProcessor(nil, nil, zap.NewNop())
	for name, body := range map[string]string{"envelope": bodyEnvelope(t), "older NIP-44 body": string(bareNIP44(t))} {
		t.Run(name, func(t *testing.T) {
			m, err := p.parseMessage(sentRaw(t, "bob@cloistr.xyz", body))
			if err != nil {
				t.Fatal(err)
			}
			if !m.IsEncrypted || m.Body != body || m.EncryptedBy != envelopeSender(t) {
				t.Fatalf("encrypted=%v by=%q, body unchanged=%v", m.IsEncrypted, m.EncryptedBy, m.Body == body)
			}
		})
	}
}

// The headers are the sender's claim: a false one must not hide the text.
func TestFalseEncryptionClaimsAreShownAsText(t *testing.T) {
	env := bodyEnvelope(t)
	for name, c := range map[string]struct{ headers, body string }{
		"claims, but plain text":     {"X-Nostr-Encrypted: true\r\n", "hello"},
		"claims, broken envelope":    {"X-Nostr-Encrypted: true\r\n", env[:len(env)-9]},
		"claims, bare without key":   {"X-Nostr-Encrypted: true\r\nX-Nostr-Sender: nonsense\r\n", string(bareNIP44(t))},
		"value is not true":          {"X-Nostr-Encrypted: yes\r\n", env},
		"old misspelt header":        {"X-Nostr-Encryption: nip44\r\n", "hello"},
		"claims, with an HTML part ": {"X-Nostr-Encrypted: true\r\nContent-Type: text/html\r\n", env},
	} {
		t.Run(name, func(t *testing.T) {
			m := parseRaw(t, c.headers, c.body)
			if m.IsEncrypted {
				t.Error("treated as encrypted")
			}
			if strings.TrimSpace(m.Body+m.HTMLBody) != c.body {
				t.Errorf("text changed: %q", m.Body+m.HTMLBody)
			}
		})
	}
}

// refusingSigner fails the test if the server asks it to decrypt.
type refusingSigner struct {
	*localNIP44Signer
	t *testing.T
}

func (s refusingSigner) CanDecrypt() bool { return true }
func (s refusingSigner) Decrypt(context.Context, string, string) (string, error) {
	s.t.Error("the server tried to decrypt client-encrypted mail")
	return "", nil
}

type refusingStore struct{ s refusingSigner }

func (r refusingStore) GetSigner(context.Context, string) (encryption.Signer, error) {
	return r.s, nil
}
func (refusingStore) SetSignerType(context.Context, string, encryption.SignerType) error { return nil }

// Received by the real receiver, opened through the real service: new mail, and
// mail stored as plain text before this was recognised.
func TestE2EEncryptedMailIsLeftToTheBrowser(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	ctx := context.Background()
	env := bodyEnvelope(t)

	fake := newRecordingBlossom()
	ts := httptest.NewServer(fake.handler())
	defer ts.Close()
	servers := []blossom.Server{{URL: ts.URL}}
	sealer, svcKey := newTestSealer(t), newServiceSigner(t)
	f.proc.SetAttachmentUploader(NewBlossomAttachmentUploader(svcKey, sealer, servers, 1, zap.NewNop()))
	idSvc := identity.NewService(staticAddressStore{&identity.UnifiedAddress{Npub: pk, LocalPart: "x", Email: addr, Verified: true}}, nopResolver{}, zap.NewNop())
	encSvc := encryption.NewEncryptionService(refusingStore{refusingSigner{&localNIP44Signer{pubkey: pk}, t}}, zap.NewNop())
	svc := NewService(idSvc, nil, encSvc, f.db, zap.NewNop()).WithBlossom(servers, 1).WithAttachmentSealing(sealer, svcKey)

	file := string(clientEnvelope(t))
	mustDeliver(t, f, addr, sentRaw(t, addr, env, transport.Attachment{
		Filename: "encrypted", ContentType: encryption.EncryptedAttachmentContentType, Data: []byte(file)}))
	old := &storage.Email{MailboxPubkey: pk, FromAddress: "a@cloistr.xyz", ToAddress: addr, Subject: "Encrypted message", Body: env + "\r\n", Direction: "received"}
	if err := f.db.CreateEmail(ctx, old); err != nil {
		t.Fatal(err)
	}

	list, _, err := svc.ListEmails(ctx, pk, nil, storage.ListOptions{Limit: 10})
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %d, %v", len(list), err)
	}
	for _, e := range list {
		if !e.IsEncrypted {
			t.Errorf("%s: not marked encrypted in the list", e.ID)
		}
		got, err := svc.GetEmail(ctx, pk, e.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !got.IsEncrypted || !got.RequiresClientDecryption || got.EncryptedBody != env || got.Body != "" || got.SenderPubkey != envelopeSender(t) {
			t.Errorf("%s: encrypted=%v client=%v envelope intact=%v plain body=%q sender=%q", e.ID,
				got.IsEncrypted, got.RequiresClientDecryption, got.EncryptedBody == env, got.Body, got.SenderPubkey)
		}
		for _, a := range got.Attachments {
			res, err := svc.GetAttachment(ctx, pk, e.ID, a.ID)
			if err != nil || !res.RequiresClientDecryption || res.Ciphertext != file || len(res.Data) != 0 {
				t.Errorf("attachment not left to the browser: %+v, %v", res, err)
			}
		}
	}
	if row, _ := f.db.GetEmail(ctx, old.ID); row.IsEncrypted {
		t.Error("the stored row was rewritten")
	}
}
