package email

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"net/textproto"
	"sync/atomic"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blobseal"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// Needs a Postgres; see internal/testdb.

// A message whose attachment the file server does not take now is refused with
// "try again later" and not stored. The sender's next try brings it whole, once.
// Everything here is real but the file server.
func TestInboundMailWaitsForTheFileServer(t *testing.T) {
	answer := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(code)
		}
	}
	for name, trouble := range map[string]http.HandlerFunc{
		"503": answer(http.StatusServiceUnavailable),
		"429": answer(http.StatusTooManyRequests),
		"no answer": func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		},
		"hangs up": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel() // "no answer" takes Mail's whole 30 seconds
			var well atomic.Bool
			files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !well.Load() {
					trouble(w, r)
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(http.StatusCreated)
			}))
			t.Cleanup(files.Close)

			f := newInboundFixture(t)
			pub, addr := f.user(t)
			auth, err := blossom.NewLocalAuthSigner(nostr.GeneratePrivateKey())
			if err != nil {
				t.Fatal(err)
			}
			sealer, err := blobseal.NewSealer(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
			if err != nil {
				t.Fatal(err)
			}
			f.proc.SetAttachmentUploader(NewBlossomAttachmentUploader(auth, sealer,
				[]blossom.Server{{URL: files.URL}}, 1, zap.NewNop()))
			mail := startMailServer(t, f)
			message := withPDF(addr, newMsgID())

			err = smtp.SendMail(mail, nil, "s@example.org", []string{addr}, message)
			var refused *textproto.Error
			if !errors.As(err, &refused) || refused.Code != 451 {
				t.Errorf("answer to the sender: %v, want 451", err)
			}
			if n := len(f.inbox(t, pub)); n != 0 {
				t.Errorf("%d messages stored without their file", n)
			}

			well.Store(true)
			if err := smtp.SendMail(mail, nil, "s@example.org", []string{addr}, message); err != nil {
				t.Fatalf("the sender's next try: %v", err)
			}
			got := f.inbox(t, pub)
			if len(got) != 1 {
				t.Fatalf("%d messages after the next try, want 1", len(got))
			}
			atts, err := f.db.GetAttachmentsByEmail(t.Context(), got[0].ID)
			if err != nil || len(atts) != 1 || atts[0].BlossomSHA256 == nil {
				t.Fatalf("the attachment is not there: %+v, %v", atts, err)
			}
		})
	}
}

// startMailServer runs the inbound server on a free port.
func startMailServer(t *testing.T, f *inboundFixture) string {
	t.Helper()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()
	server := transport.NewSMTPServer(&transport.SMTPServerConfig{
		ListenAddr: addr, Domain: "cloistr.xyz", AllowedDomains: []string{"cloistr.xyz"},
	}, f.proc, f.proc, zap.NewNop())
	go func() { _ = server.Start() }()
	t.Cleanup(func() { _ = server.Stop() })
	for range 100 {
		if c, err := net.Dial("tcp", addr); err == nil {
			_ = c.Close()
			return addr
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the mail server did not start")
	return ""
}
