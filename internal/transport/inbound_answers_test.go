package transport

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/emersion/go-smtp"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// What the server answers, and whether the message was really handed over.

type recordingHandler struct {
	got []string
	err error
}

func (h *recordingHandler) HandleMessage(_ context.Context, _ string, _ []string, data []byte) error {
	h.got = append(h.got, string(data))
	return h.err
}

type validatorFunc func(string) error

func (f validatorFunc) ValidateRecipient(_ context.Context, a string) error { return f(a) }

// answerSession returns a session whose bounce records can be counted in logs.
func answerSession(h MessageHandler, v RecipientValidator, from string) (*smtpSession, *observer.ObservedLogs) {
	core, logs := observer.New(zap.InfoLevel)
	logger := zap.New(core)
	srv := NewSMTPServer(nil, h, v, logger, WithBounceHandler(NewBounceHandler(nil, logger)))
	return &smtpSession{backend: &smtpBackend{server: srv}, logger: logger, from: from, to: []string{"b@cloistr.xyz"}}, logs
}

func smtpCode(err error) int {
	var e *smtp.SMTPError
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

func bouncesRecorded(logs *observer.ObservedLogs) int {
	return logs.FilterMessage("Bounce processed").Len()
}

func TestBouncesAndLookalikesReachTheMailbox(t *testing.T) {
	for name, c := range map[string]struct{ from, msg string }{
		"real bounce": {"", "From: mailer-daemon@example.org\r\nSubject: Delivery Status Notification (Failure)\r\n" +
			"Content-Type: multipart/report; report-type=delivery-status; boundary=B\r\n\r\n--B\r\n\r\nfailed\r\n--B--\r\n"},
		"out of office":           {"", "From: a@example.org\r\nSubject: Out of office\r\nAuto-Submitted: auto-replied\r\n\r\nback Monday\r\n"},
		"person writing about it": {"a@example.org", "From: a@example.org\r\nSubject: Re: your undeliverable parcel\r\n\r\ncall me\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			h := &recordingHandler{}
			s, logs := answerSession(h, nil, c.from)
			if err := s.Data(strings.NewReader(c.msg)); err != nil {
				t.Fatalf("Data: %v", err)
			}
			if len(h.got) != 1 {
				t.Fatalf("accepted, but handed over %d times", len(h.got))
			}
			if n := bouncesRecorded(logs); n != 1 {
				t.Errorf("recorded %d bounces, want 1", n)
			}
		})
	}
}

func TestBounceIsRecordedOnceAcrossRetries(t *testing.T) {
	h := &recordingHandler{err: errors.New("database down")}
	s, logs := answerSession(h, nil, "")
	msg := "From: d@example.org\r\nSubject: failure notice\r\n\r\nx\r\n"
	if err := s.Data(strings.NewReader(msg)); smtpCode(err) != 451 {
		t.Fatalf("got %v, want 451", err)
	}
	h.err = nil
	if err := s.Data(strings.NewReader(msg)); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := bouncesRecorded(logs); n != 1 {
		t.Errorf("recorded %d bounces, want 1", n)
	}
}

func TestNoHandlerDoesNotAccept(t *testing.T) {
	s, _ := answerSession(nil, nil, "a@example.org")
	if err := s.Data(strings.NewReader("Subject: x\r\n\r\ny\r\n")); smtpCode(err) != 451 {
		t.Fatalf("got %v, want 451", err)
	}
}

func TestRcptLookupFailureIsTemporary(t *testing.T) {
	for want, v := range map[int]validatorFunc{
		451: func(string) error { return fmt.Errorf("%w: timeout", ErrRecipientLookup) },
		550: func(a string) error { return fmt.Errorf("no such recipient: %s", a) },
	} {
		s, _ := answerSession(&recordingHandler{}, v, "a@example.org")
		if err := s.Rcpt("b@cloistr.xyz", nil); smtpCode(err) != want {
			t.Errorf("got %v, want %d", err, want)
		}
	}
}
