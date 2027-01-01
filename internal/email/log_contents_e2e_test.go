package email

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Needs a Postgres; see internal/testdb.

type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// chattyServer is a mail server that refuses anybody called gone-*, and quotes
// the address and some of the message in its answer.
func chattyServer(t *testing.T) (host string, port int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				r := bufio.NewReader(c)
				say := func(s string) { _, _ = fmt.Fprintf(c, "%s\r\n", s) }
				say("220 hi")
				for data := false; ; {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					switch {
					case data:
						if line == ".\r\n" {
							data = false
							say("250 taken")
						}
					case strings.HasPrefix(line, "RCPT TO:<gone-"):
						say("550 5.1.1 " + strings.TrimSpace(line) + " Winifred Outbox has moved away")
					case strings.HasPrefix(line, "DATA"):
						data = true
						say("354 go on")
					case strings.HasPrefix(line, "QUIT"):
						say("221 bye")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	h, p, _ := net.SplitHostPort(l.Addr().String())
	port, _ = strconv.Atoi(p)
	return h, port
}

// One mail in and one mail out, with what can go wrong on the way, logged at
// the most detailed level: no line may hold what would identify a person or
// show what they wrote.
func TestNoLineHoldsPersonalContent(t *testing.T) {
	var log lines
	logger := zap.New(logsafe.Wrap(zapcore.NewCore(
		zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig()), zapcore.AddSync(&log), zapcore.DebugLevel)))
	ctx := context.Background()

	f := newInboundFixtureLogging(t, logger)
	pub, addr := f.user(t)
	db := f.db

	// In: over a real connection.
	proc := f.proc
	proc.SetAttachmentUploader(&scriptedUploader{errs: []error{
		errors.New(`file server down while saving "inbound-scan.pdf"`), nil,
		&blossom.StatusError{Code: 413, Reason: "inbound-scan.pdf is too large"},
	}})
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	in := free.Addr().String()
	_ = free.Close()
	server := transport.NewSMTPServer(&transport.SMTPServerConfig{ListenAddr: in, Domain: "cloistr.xyz", AllowedDomains: []string{"cloistr.xyz"}},
		proc, proc, logger, transport.WithBounceHandler(transport.NewBounceHandler(db.DB(), logger)))
	go func() { _ = server.Start() }()
	t.Cleanup(func() { _ = server.Stop() })
	for i := 0; ; i++ {
		c, err := net.Dial("tcp", in)
		if err == nil {
			_ = c.Close()
			break
		}
		if i == 100 {
			t.Fatalf("the mail server does not start: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	mail := func(from, to, id, subject string) error {
		return smtp.SendMail(in, nil, from, []string{to}, []byte(
			"From: Penelope Inbox <"+from+">\r\nTo: "+to+"\r\nSubject: "+subject+"\r\nMessage-ID: "+id+"\r\n"+
				"Content-Type: multipart/mixed; boundary=B\r\n\r\n"+
				"--B\r\nContent-Type: text/plain\r\n\r\nInbound body words\r\n"+
				"--B\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"inbound-scan.pdf\"\r\n\r\nPDF\r\n--B--\r\n"))
	}
	const from = "penelope@inbox-sender.example"
	if err := mail(from, addr, "<penelope-1@inbox-sender.example>", "Inbound subject words"); err == nil {
		t.Fatal("a mail whose attachment cannot be saved was taken")
	}
	for _, id := range []string{"<penelope-1@inbox-sender.example>", "<penelope-2@inbox-sender.example>"} {
		if err := mail(from, addr, id, "Inbound subject words"); err != nil {
			t.Fatalf("mail in: %v", err)
		}
	}
	if err := mail(from, "stranger-name@cloistr.xyz", "<penelope-3@inbox-sender.example>", "Inbound subject words"); err == nil {
		t.Fatal("a mail to nobody was taken")
	}
	if err := mail("", addr, "<penelope-4@inbox-sender.example>", "Undeliverable: Inbound subject words"); err != nil {
		t.Fatalf("bounce in: %v", err)
	}
	if n := len(f.inbox(t, pub)); n != 3 {
		t.Fatalf("%d messages in the mailbox, want 3", n)
	}

	// Out: one recipient is refused.
	host, port := chattyServer(t)
	smtpOut, err := transport.NewSMTPTransport(&transport.SMTPConfig{Host: host, Port: port, Timeout: 5 * time.Second}, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	manager := transport.NewManager(logger)
	manager.RegisterTransport(smtpOut)
	sk := nostr.GeneratePrivateKey()
	enc := encryption.NewEncryptionService(localSignerStore{&localNIP44Signer{sk: sk, pubkey: pub}}, logger)
	ids := identity.NewService(staticAddressStore{&identity.UnifiedAddress{Npub: pub, LocalPart: strings.Split(addr, "@")[0], Email: addr, Verified: true}}, nopResolver{}, logger)
	svc := NewService(ids, manager, enc, db, logger).WithBlossom([]blossom.Server{{URL: "http://127.0.0.1:1", Priority: 0}}, 1)
	res, err := svc.Send(ctx, &SendRequest{
		SenderNpub: pub, To: []string{"walter@outbox-friend.example", "gone-winifred@outbox-friend.example"},
		BCC: []string{"secret-copy@outbox-hidden.example"}, Subject: "Outbound subject words", Body: "Outbound body words",
		EncryptionMode: encryption.ModeNone,
		Attachments:    []AttachmentInput{{Filename: "outbound-plan.pdf", ContentType: "application/pdf", Data: []byte("PDF")}},
	})
	if res == nil {
		t.Fatalf("mail out: %v", err)
	}
	if _, err := db.SearchContacts(ctx, pub, "searched-name", 5); err != nil {
		t.Fatal(err)
	}

	got := log.String()
	for _, must := range []string{"Message received", "Stored inbound email", "Email sent via SMTP, but not surely to everybody", `"not_delivered": 1`, pub[:8]} {
		if !strings.Contains(got, must) {
			t.Errorf("the log lacks %q, so this test does not see what it should", must)
		}
	}
	for _, l := range strings.Split(got, "\n") {
		if strings.Contains(l, "Stored inbound email") && strings.Contains(l, "cloistr.xyz") {
			t.Errorf("a mail that arrived is logged with the recipient's domain: %s", l)
		}
	}
	npub, _ := nip19.EncodePublicKey(pub)
	never := []string{
		addr, strings.Split(addr, "@")[0], pub, npub, pub[:9], "password", "postgres://",
		"penelope", "Penelope", "inbox-sender", "Inbound subject", "Inbound body", "inbound-scan", "stranger-name",
		"walter", "winifred", "Winifred", "secret-copy", "Outbound subject", "Outbound body", "outbound-plan", "searched-name",
	}
	for _, line := range strings.Split(got, "\n") {
		for _, bad := range never {
			if strings.Contains(line, bad) {
				t.Errorf("%q is in the log: %s", bad, line)
			}
		}
	}
}
