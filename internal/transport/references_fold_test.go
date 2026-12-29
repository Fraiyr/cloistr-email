package transport

import (
	"bytes"
	"context"
	"fmt"
	"net/mail"
	"strings"
	"testing"

	"github.com/emersion/go-msgauth/dkim"
)

// A long reply chain folds its References header: no line passes the
// 998-character limit, readers recover every id in order, and the DKIM
// signature still verifies. On one line, 50 ids of this length come to
// about 2300 characters, which servers refuse or re-wrap (breaking DKIM).
func TestReferencesFoldedForLongChain(t *testing.T) {
	var refs []string
	for i := 0; i < 50; i++ {
		refs = append(refs, fmt.Sprintf("<%08d.reply-chain-message@mail.cloistr.xyz>", i))
	}
	signer := genDKIMSigner(t, "cloistr.xyz")

	tr := newTestTransport(t)
	raw, err := tr.buildRawEmail(context.Background(), &Message{
		FromAddress: "alice@cloistr.xyz",
		ToAddresses: []string{"bob@example.com"},
		Subject:     "Re: long thread",
		InReplyTo:   refs[len(refs)-1],
		References:  refs,
		Body:        "reply 51",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Sign with the library and the transport's own options, so this checks
	// folding against DKIM canonicalisation independently of Sign's header
	// assembly (fixed separately in !240).
	var sb bytes.Buffer
	if err := dkim.Sign(&sb, bytes.NewReader(raw), signer.options); err != nil {
		t.Fatalf("dkim sign: %v", err)
	}
	signed := sb.Bytes()

	hdr, _ := headerBlock(signed)
	for i, line := range strings.Split(hdr, "\r\n") {
		if len(line) > 998 {
			t.Errorf("header line %d is %d characters, limit 998", i, len(line))
		}
		if strings.HasPrefix(line, "References:") && len(line) > maxFoldedLine {
			t.Errorf("first References line is %d characters, want <= %d", len(line), maxFoldedLine)
		}
	}

	msg, err := mail.ReadMessage(bytes.NewReader(signed))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := strings.Fields(msg.Header.Get("References"))
	if len(got) != len(refs) {
		t.Fatalf("References has %d ids after unfolding, want %d", len(got), len(refs))
	}
	for i := range refs {
		if got[i] != refs[i] {
			t.Fatalf("id %d = %q, want %q", i, got[i], refs[i])
		}
	}

	verifications, err := dkim.VerifyWithOptions(bytes.NewReader(signed), &dkim.VerifyOptions{
		LookupTXT: func(domain string) ([]string, error) {
			return []string{signer.GenerateDKIMDNSRecord()}, nil
		},
	})
	if err != nil {
		t.Fatalf("dkim verify: %v", err)
	}
	if len(verifications) != 1 || verifications[0].Err != nil {
		t.Fatalf("dkim verification failed: n=%d err=%v", len(verifications), verifications[0].Err)
	}
	signedRefs := false
	for _, h := range verifications[0].HeaderKeys {
		if strings.EqualFold(h, "References") {
			signedRefs = true
		}
	}
	if !signedRefs {
		t.Error("DKIM signature does not cover References")
	}
}

func TestFoldIDHeaderShortChainStaysOnOneLine(t *testing.T) {
	got := foldIDHeader("References", []string{"a@b", "c@d"})
	if got != "References: <a@b> <c@d>\r\n" {
		t.Errorf("got %q", got)
	}
}
