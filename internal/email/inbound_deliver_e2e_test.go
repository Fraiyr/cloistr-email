package email

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/metrics"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/prometheus/client_golang/prometheus"
)

// Run with DATABASE_URL set; see inbound_store_failure_e2e_test.go.

// scriptedUploader fails each upload with the next error in the list, and
// succeeds once the list is used up.
type scriptedUploader struct{ errs []error }

func (u *scriptedUploader) UploadFor(_ context.Context, id string, _ []byte) (StoredBlob, error) {
	if len(u.errs) > 0 {
		err := u.errs[0]
		u.errs = u.errs[1:]
		if err != nil {
			return StoredBlob{}, err
		}
	}
	return StoredBlob{SHA256: strings.Repeat("a", 64), URL: "http://b/" + id, Key: "k"}, nil
}

func (f *inboundFixture) deliver(to []string, data []byte) error {
	return f.proc.HandleMessage(context.Background(), "s@example.org", to, data)
}

func mustDeliver(t *testing.T, f *inboundFixture, addr string, data []byte) {
	t.Helper()
	if err := f.deliver([]string{addr}, data); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}
}

func withPDF(to, msgID string) []byte {
	return []byte("From: s@example.org\r\nTo: " + to + "\r\nSubject: file\r\nMessage-ID: " + msgID + "\r\n" +
		"Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Type: text/plain\r\n\r\nsee file\r\n" +
		"--B\r\nContent-Type: application/pdf; name=\"invoice.pdf\"\r\nContent-Disposition: attachment; filename=\"invoice.pdf\"\r\n\r\nPDFDATA\r\n--B--\r\n")
}

// counterValue reads a counter as Prometheus would scrape it. label is the
// value of its only label, or "".
func counterValue(t *testing.T, name, label string) float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			if label == "" || m.GetLabel()[0].GetValue() == label {
				return m.GetCounter().GetValue()
			}
		}
	}
	t.Fatalf("metric %s{%s} is not exported", name, label)
	return 0
}

func isPermanent(err error) bool {
	var perm *transport.PermanentError
	return errors.As(err, &perm)
}

func TestInboundUnusableMessageIDsDoNotCollide(t *testing.T) {
	for name, header := range map[string]string{
		"empty brackets": "Message-ID: <>\r\n",
		"blank":          "Message-ID:  \r\n",
		"unprintable":    "Message-ID: <\x01\x02>\r\n",
		"missing":        "",
	} {
		t.Run(name, func(t *testing.T) {
			f := newInboundFixture(t)
			pk, addr := f.user(t)
			mustDeliver(t, f, addr, rawMail(addr, header, "first"))
			mustDeliver(t, f, addr, rawMail(addr, header, "second"))
			if n := len(f.inbox(t, pk)); n != 2 {
				t.Fatalf("%d messages stored, want both", n)
			}
			mustDeliver(t, f, addr, rawMail(addr, header, "second")) // a retry
			if n := len(f.inbox(t, pk)); n != 2 {
				t.Fatalf("%d messages after a retry, want still 2", n)
			}
		})
	}
}

func TestInboundRetryWithoutMessageIDDoesNotDuplicate(t *testing.T) {
	f := newInboundFixture(t)
	pkA, a := f.user(t)
	pkB, b := f.user(t)
	data := []byte(strings.Replace(string(withPDF(a+", "+b, "x")), "Message-ID: x\r\n", "", 1))
	f.proc.SetAttachmentUploader(&scriptedUploader{errs: []error{nil, errors.New("file server down")}})
	err := f.deliver([]string{a, b}, data)
	if err == nil || isPermanent(err) {
		t.Fatalf("first attempt = %v, want a temporary error", err)
	}
	if err := f.deliver([]string{a, b}, data); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if na, nb := len(f.inbox(t, pkA)), len(f.inbox(t, pkB)); na != 1 || nb != 1 {
		t.Fatalf("copies after the retry: %d and %d, want 1 and 1", na, nb)
	}
}

// Reusing someone's Message-ID must not make their mail vanish.
func TestInboundReusedMessageIDKeepsBothMessages(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	id := "Message-ID: " + newMsgID() + "\r\n"
	squat := strings.Replace(string(rawMail(addr, id, "squatting")), "s@example.org", "mallory@example.net", 1)
	mustDeliver(t, f, addr, []byte(squat))
	real := rawMail(addr, id, "the real message")
	mustDeliver(t, f, addr, real)
	mustDeliver(t, f, addr, real) // and its retry adds nothing
	got := f.inbox(t, pk)
	if len(got) != 2 {
		t.Fatalf("%d messages, want the real one and the other", len(got))
	}
	if !strings.Contains(got[0].Body+got[1].Body, "the real message") {
		t.Fatal("the real message is missing")
	}
}

func TestInboundSameIDAndTextButOtherAttachmentIsKept(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	f.proc.SetAttachmentUploader(&scriptedUploader{})
	first := withPDF(addr, newMsgID())
	mustDeliver(t, f, addr, first)
	mustDeliver(t, f, addr, []byte(strings.Replace(string(first), "PDFDATA", "OTHER PDF DATA", 1)))
	if n := len(f.inbox(t, pk)); n != 2 {
		t.Fatalf("%d messages, want 2", n)
	}
}

func TestInboundAttachmentFailureIsRetriedThenComplete(t *testing.T) {
	f := newInboundFixture(t)
	pk, addr := f.user(t)
	f.proc.SetAttachmentUploader(&scriptedUploader{errs: []error{&blossom.StatusError{Code: 503}}})
	before := counterValue(t, "cloistr_email_inbound_not_stored_total", metrics.NotStoredTemporary)
	data := withPDF(addr, newMsgID())

	err := f.deliver([]string{addr}, data)
	if err == nil || isPermanent(err) {
		t.Fatalf("got %v, want a temporary error", err)
	}
	if n := len(f.inbox(t, pk)); n != 0 {
		t.Fatalf("%d messages stored without their attachment", n)
	}
	if got := counterValue(t, "cloistr_email_inbound_not_stored_total", metrics.NotStoredTemporary); got != before+1 {
		t.Errorf("not-stored counter went %v -> %v, want +1", before, got)
	}

	mustDeliver(t, f, addr, data)
	got := f.inbox(t, pk)
	if len(got) != 1 {
		t.Fatalf("%d messages after the retry, want 1", len(got))
	}
	atts, _ := f.db.GetAttachmentsByEmail(context.Background(), got[0].ID)
	if len(atts) != 1 || atts[0].BlossomSHA256 == nil {
		t.Fatalf("attachment not saved: %+v", atts)
	}
}

// When no retry can save the file, the message arrives and names it.
func TestInboundUnsaveableAttachmentIsDeliveredByName(t *testing.T) {
	for name, up := range map[string]AttachmentUploader{
		"refused by the file server": &scriptedUploader{errs: []error{&blossom.StatusError{Code: 413}}},
		"no storage configured":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newInboundFixture(t)
			pk, addr := f.user(t)
			f.proc.SetAttachmentUploader(up)
			before := counterValue(t, "cloistr_email_inbound_attachments_missing_total", "")
			mustDeliver(t, f, addr, withPDF(addr, newMsgID()))
			got := f.inbox(t, pk)
			if len(got) != 1 {
				t.Fatalf("%d messages, want 1", len(got))
			}
			atts, _ := f.db.GetAttachmentsByEmail(context.Background(), got[0].ID)
			if len(atts) != 1 || atts[0].Filename != "invoice.pdf" || atts[0].BlossomSHA256 != nil {
				t.Fatalf("want one row naming invoice.pdf without content: %+v", atts)
			}
			if got := counterValue(t, "cloistr_email_inbound_attachments_missing_total", ""); got != before+1 {
				t.Errorf("missing counter went %v -> %v, want +1", before, got)
			}
		})
	}
}

// What can never be stored is refused at once, so the sender gets a bounce.
func TestInboundNeverStorableIsRefused(t *testing.T) {
	f := newInboundFixture(t)
	_, addr := f.user(t)
	if err := f.deliver([]string{"gone-" + addr}, rawMail(addr, "", "hi")); !isPermanent(err) {
		t.Errorf("vanished recipient: got %v, want a permanent error", err)
	}
	// An incompressible From too long for the database's index.
	var b strings.Builder
	for b.Len() < 9000 {
		b.WriteString(newMsgID()[1:21])
	}
	data := strings.Replace(string(rawMail(addr, "", "hi")), "Sender <s@example.org>", b.String(), 1)
	if err := f.deliver([]string{addr}, []byte(data)); !isPermanent(err) {
		t.Errorf("data the database refuses: got %v, want a permanent error", err)
	}
	// One recipient who may still get it keeps the sender retrying.
	f.proc.SetAttachmentUploader(&scriptedUploader{errs: []error{errors.New("down")}})
	err := f.deliver([]string{"gone-" + addr, addr}, withPDF(addr, newMsgID()))
	if err == nil || isPermanent(err) {
		t.Errorf("mixed: got %v, want a temporary error", err)
	}
}
