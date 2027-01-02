package transport

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/emersion/go-msgauth/dkim"
)

// A message this transport signs verifies with the published key. Until
// 2026-12-29 the header went out as "DKIM-Signature: DKIM-Signature: ...",
// which receivers cannot parse, so every outbound signature failed.
func TestDKIMSignedMessageVerifies(t *testing.T) {
	signer := genDKIMSigner(t, "cloistr.xyz")
	raw, err := newTestTransport(t).buildRawEmail(context.Background(), &Message{
		FromAddress: "alice@cloistr.xyz",
		ToAddresses: []string{"bob@example.com"},
		Subject:     "hello",
		Body:        "body",
	})
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(raw)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	first := strings.SplitN(string(signed), "\r\n", 2)[0]
	if strings.Count(strings.ToLower(first), "dkim-signature:") != 1 {
		t.Errorf("first header line names DKIM-Signature more than once: %.40q", first)
	}

	vs, err := dkim.VerifyWithOptions(bytes.NewReader(signed), &dkim.VerifyOptions{
		LookupTXT: func(string) ([]string, error) { return []string{signer.GenerateDKIMDNSRecord()}, nil },
	})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(vs) != 1 {
		t.Fatalf("got %d signatures, want 1", len(vs))
	}
	if vs[0].Err != nil {
		t.Fatalf("signature does not verify: %v", vs[0].Err)
	}
	if vs[0].Domain != "cloistr.xyz" {
		t.Errorf("signing domain %q, want cloistr.xyz", vs[0].Domain)
	}
}
