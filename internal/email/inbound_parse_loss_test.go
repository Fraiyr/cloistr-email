package email

import (
	"context"
	"errors"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"go.uber.org/zap"
)

func parseRaw(t *testing.T, headers, body string) *ParsedMessage {
	t.Helper()
	p := NewInboundProcessor(nil, nil, zap.NewNop())
	m, err := p.parseMessage([]byte("From: a@example.org\r\nTo: b@cloistr.xyz\r\n" + headers + "\r\n" + body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return m
}

const mixed = "Content-Type: multipart/mixed; boundary=B\r\n"

func TestParseTruncatedMultipartKeepsWhatArrived(t *testing.T) {
	m := parseRaw(t, mixed, "--B\r\nContent-Type: text/plain\r\n\r\nthe text\r\n"+
		"--B\r\nContent-Type: application/pdf; name=a.pdf\r\n\r\nPDF CUT OF")
	if !strings.Contains(m.Body, "the text") {
		t.Errorf("text lost: %q", m.Body)
	}
	if len(m.Attachments) != 1 || string(m.Attachments[0].Data) != "PDF CUT OF" {
		t.Errorf("partial attachment lost: %+v", m.Attachments)
	}

	m = parseRaw(t, mixed, "--B\r\nContent-Type: text/plain\r\n\r\nonly part, cut o")
	if !strings.Contains(m.Body, "only part") {
		t.Errorf("text of the cut part lost: %q", m.Body)
	}
}

func TestParseUnreadableMultipartShowsRawBody(t *testing.T) {
	if m := parseRaw(t, mixed, "no boundary anywhere"); !strings.Contains(m.Body, "no boundary anywhere") {
		t.Errorf("raw body lost: %q", m.Body)
	}
}

func TestParseKeepsEveryInlineTextPart(t *testing.T) {
	m := parseRaw(t, mixed, "--B\r\nContent-Type: text/plain\r\n\r\nbefore\r\n"+
		"--B\r\nContent-Type: image/png; name=x.png\r\n\r\nPNG\r\n"+
		"--B\r\nContent-Type: text/plain\r\n\r\nafter\r\n"+
		"--B\r\n\r\nno content type\r\n--B--\r\n")
	for _, want := range []string{"before", "after", "no content type"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("%q lost: body %q", want, m.Body)
		}
	}
	if len(m.Attachments) != 1 {
		t.Errorf("%d attachments, want the image only", len(m.Attachments))
	}
}

func TestParseFooterIsInBothViews(t *testing.T) {
	m := parseRaw(t, mixed, "--B\r\nContent-Type: multipart/alternative; boundary=A\r\n\r\n"+
		"--A\r\nContent-Type: text/plain\r\n\r\nhello\r\n--A\r\nContent-Type: text/html\r\n\r\n<p>hello</p>\r\n--A--\r\n"+
		"--B\r\nContent-Type: text/plain\r\n\r\nfooter <b>\r\n--B--\r\n")
	if !strings.Contains(m.Body, "footer <b>") || !strings.Contains(m.HTMLBody, "footer &lt;b&gt;") {
		t.Errorf("footer missing or not escaped:\nplain %q\nhtml  %q", m.Body, m.HTMLBody)
	}
	if strings.Count(m.Body, "hello") != 1 || strings.Count(m.HTMLBody, "hello") != 1 {
		t.Errorf("alternative versions were joined:\nplain %q\nhtml  %q", m.Body, m.HTMLBody)
	}
}

func TestParseFooterDoesNotBreakEncryptedText(t *testing.T) {
	env := bodyEnvelope(t)
	m := parseRaw(t, mixed+"X-Nostr-Encrypted: true\r\n", "--B\r\nContent-Type: text/plain\r\n\r\n"+env+"\r\n"+
		"--B\r\nContent-Type: text/plain\r\n\r\nlist footer\r\n--B--\r\n")
	if !m.IsEncrypted || m.Body != env {
		t.Errorf("ciphertext changed (encrypted=%v): %q", m.IsEncrypted, m.Body)
	}
	if len(m.Attachments) != 1 || !strings.Contains(string(m.Attachments[0].Data), "list footer") {
		t.Errorf("footer lost: %+v", m.Attachments)
	}
}

func TestParseSingleFileMessageIsAnAttachment(t *testing.T) {
	m := parseRaw(t, "Content-Type: application/pdf; name=\"scan.pdf\"\r\nContent-Transfer-Encoding: base64\r\n", "UERGREFUQQ==\r\n")
	if len(m.Attachments) != 1 || m.Attachments[0].Filename != "scan.pdf" || string(m.Attachments[0].Data) != "PDFDATA" {
		t.Fatalf("file not kept as an attachment: %+v, body %q", m.Attachments, m.Body)
	}
	if m.Body != "" {
		t.Errorf("file also shown as text: %q", m.Body)
	}
}

func TestValidateRecipientTellsLookupFailureFromUnknown(t *testing.T) {
	f := newInboundFixture(t)
	_, addr := f.user(t)
	ctx := context.Background()
	if err := f.proc.ValidateRecipient(ctx, addr); err != nil {
		t.Errorf("known recipient: %v", err)
	}
	if err := f.proc.ValidateRecipient(ctx, "gone-"+addr); err == nil || errors.Is(err, transport.ErrRecipientLookup) {
		t.Errorf("unknown recipient: got %v, want a plain refusal", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel() // the database cannot answer
	if err := f.proc.ValidateRecipient(cancelled, addr); !errors.Is(err, transport.ErrRecipientLookup) {
		t.Errorf("lookup failure: got %v, want ErrRecipientLookup", err)
	}
}
