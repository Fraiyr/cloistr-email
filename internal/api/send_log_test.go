package api

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/abuse"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

// relayRefusing is a mail server that knows everybody but nobody@, and has no
// time for busy@.
func relayRefusing(t *testing.T) (port int) {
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
				say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
				say("220 hi")
				text := false
				for in := bufio.NewScanner(c); in.Scan(); {
					switch line := in.Text(); {
					case text && line != ".":
					case line == "DATA":
						text = true
						say("354 go")
					case strings.HasPrefix(line, "RCPT TO:<nobody@"):
						say("550 5.1.1 No such user")
					case strings.HasPrefix(line, "RCPT TO:<busy@"):
						say("450 4.2.1 Busy")
					default:
						text = false
						say("250 ok")
					}
				}
			}()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

// From a real send to what the abuse watch and the bounce handler see.
func TestSendsAreCountedWithoutSayingToWhom(t *testing.T) {
	db := trashTestDBCustom(t, trashUser)
	smtp, err := transport.NewSMTPTransport(&transport.SMTPConfig{Host: "127.0.0.1", Port: relayRefusing(t)}, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	mgr := transport.NewManager(zap.NewNop())
	mgr.RegisterTransport(smtp)
	ids := identity.NewService(oneAddress{a: &identity.UnifiedAddress{Npub: trashUser, LocalPart: "me", Email: "me@cloistr.xyz", Verified: true}}, nil, zap.NewNop())
	h := NewEmailHandler(email.NewService(ids, mgr, nil, db, zap.NewNop()).WithSendLog(db), zap.NewNop())
	send := func(to string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v2/email/send", strings.NewReader(`{"to":[`+to+`],"subject":"secret subject","body":"b","encryption_mode":"none"}`))
		w := httptest.NewRecorder()
		h.SendEmailV2(w, req.WithContext(context.WithValue(req.Context(), contextKeyUserID, trashUser)))
		return w.Code
	}
	if got := send(`"bob@example.org","eve@example.org"`); got != http.StatusOK {
		t.Fatal(got)
	}
	if got := send(`"nobody@example.org"`); got != http.StatusUnprocessableEntity {
		t.Fatal(got)
	}

	var got []abuse.Signals
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if got, err = abuse.NewPostgresSignals(db.DB()).Collect(t.Context(), time.Hour); err != nil {
			t.Fatal(err)
		}
		if len(got) == 1 && got[0].MessagesSent == 2 {
			break
		}
	}
	if want := (abuse.Signals{Pubkey: trashUser, MessagesSent: 2, RecipientsSent: 3, RecipientsLastHour: 3, HardBounces: 1}); len(got) != 1 || got[0] != want {
		t.Fatalf("the watch sees %+v, want %+v", got, want)
	}

	var id, row string
	if err := db.DB().QueryRow(`SELECT message_id, row_to_json(s)::text FROM send_log s WHERE recipients = 2`).Scan(&id, &row); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row, "example.org") || strings.Contains(row, "secret") {
		t.Errorf("the log says to whom or what: %s", row)
	}
	if who, err := transport.SendLogResolver(db.DB())(t.Context(), "<"+id+">", ""); who != trashUser || err != nil {
		t.Errorf("a bounce of %s is attributed to %q, %v", id, who, err)
	}

	// Only old rows are purged.
	if _, err := db.DB().Exec(`UPDATE send_log SET sent_at = $1 WHERE recipients = 2`, time.Now().Add(-storage.SendLogKept-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n, err := db.PurgeSendLog(t.Context()); n != 1 || err != nil {
		t.Errorf("purged %d, %v, want 1", n, err)
	}
}
