package email

import (
	"context"
	"errors"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"go.uber.org/zap"
)

func TestStoredMode(t *testing.T) {
	sp := func(s string) *string { return &s }
	cases := []struct {
		name string
		in   *storage.Email
		want encryption.EncryptionMode
	}{
		{"explicit server", &storage.Email{EncryptionMode: sp("server"), IsEncrypted: true}, encryption.ModeServerSide},
		{"explicit client", &storage.Email{EncryptionMode: sp("client"), IsEncrypted: true}, encryption.ModeClientSide},
		{"explicit none", &storage.Email{EncryptionMode: sp("none")}, encryption.ModeNone},
		{"legacy encrypted -> client", &storage.Email{EncryptionMode: nil, IsEncrypted: true}, encryption.ModeClientSide},
		{"legacy plaintext -> none", &storage.Email{EncryptionMode: nil, IsEncrypted: false}, encryption.ModeNone},
		{"empty string -> falls back", &storage.Email{EncryptionMode: sp(""), IsEncrypted: false}, encryption.ModeNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := storedMode(tc.in); got != tc.want {
				t.Errorf("storedMode = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBodyAtRest_None(t *testing.T) {
	s := NewService(nil, nil, nil, zap.NewNop())
	body, mode := s.bodyAtRest(context.Background(), &SendRequest{
		EncryptionMode: encryption.ModeNone,
		Body:           "hello world",
	})
	if body != "hello world" || mode != "none" {
		t.Errorf("got (%q,%q), want (hello world, none)", body, mode)
	}
}

func TestBodyAtRest_Client(t *testing.T) {
	s := NewService(nil, nil, nil, zap.NewNop())
	body, mode := s.bodyAtRest(context.Background(), &SendRequest{
		EncryptionMode:   encryption.ModeClientSide,
		PreEncryptedBody: "CIPHERTEXT",
		Body:             "should be ignored",
	})
	if body != "CIPHERTEXT" || mode != "client" {
		t.Errorf("got (%q,%q), want (CIPHERTEXT, client)", body, mode)
	}
}

// Client-side mode hides the subject: the real one rides inside the encrypted
// body, and the outer one is the placeholder even if the client sent the real
// subject in the request.
func TestOuterSubject(t *testing.T) {
	cases := []struct {
		mode encryption.EncryptionMode
		want string
	}{
		{encryption.ModeClientSide, EncryptedSubjectPlaceholder},
		{encryption.ModeServerSide, "Q3 salaries"},
		{encryption.ModeNone, "Q3 salaries"},
	}
	for _, c := range cases {
		got := outerSubject(&SendRequest{Subject: "Q3 salaries", EncryptionMode: c.mode})
		if got != c.want {
			t.Errorf("%s: outer subject = %q, want %q", c.mode, got, c.want)
		}
	}
}

// TestSendServerModeRefused: Service.Send with mode "server" or any unknown
// mode must return ErrUnknownEncryptionMode and nothing must reach the SMTP
// transport. The check fires before identitySvc/transport are touched, so nil
// deps are safe here.
func TestSendServerModeRefused(t *testing.T) {
	svc := NewService(nil, nil, nil, zap.NewNop())
	for _, mode := range []encryption.EncryptionMode{
		encryption.ModeServerSide,
		"bogus",
		"SERVER",
	} {
		t.Run(string(mode), func(t *testing.T) {
			_, err := svc.Send(context.Background(), &SendRequest{
				SenderNpub:     "pub",
				To:             []string{"bob@example.com"},
				Subject:        "s",
				Body:           "b",
				EncryptionMode: mode,
			})
			if !errors.Is(err, ErrUnknownEncryptionMode) {
				t.Errorf("Send(%s): err = %v, want ErrUnknownEncryptionMode", mode, err)
			}
		})
	}
}
