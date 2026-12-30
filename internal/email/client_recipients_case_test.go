package email

import (
	"os"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
)

// From review: map order decided when one address came twice in different case.
// accepted counts how often a client-mode send sealed to its author alone passes every recipient check.
func accepted(t *testing.T, mk func(me string) *SendRequest) int {
	raw, err := os.ReadFile("../encryption/testdata/browser_self_sealed_body.json")
	if err != nil {
		t.Fatal(err)
	}
	me, _ := encryption.BodySender(string(raw))
	n := 0
	for i := 0; i < 400; i++ {
		req := mk(me)
		req.PreEncryptedBody = string(raw)
		resolved := map[string]string{}
		for _, l := range [][]string{req.To, req.CC, req.BCC} {
			for _, a := range l {
				if strings.EqualFold(strings.TrimSpace(a), "carol@x") {
					resolved[a] = carolPK
				} else {
					resolved[a] = me
				}
			}
		}
		if checkClientNoBCC(req) != nil {
			continue
		}
		if _, err := checkClientRecipientsCovered(req); err != nil {
			continue
		}
		if checkClientKeysMatchResolved(req, resolved) == nil {
			n++
		}
	}
	return n
}

func TestMailSealedToItsAuthorReachesNobodyElse(t *testing.T) {
	for name, mk := range map[string]func(string) *SendRequest{
		"to": func(me string) *SendRequest {
			return &SendRequest{To: []string{"carol@x"}, RecipientPubkeys: map[string]string{"carol@x": carolPK}}
		},
		"cc": func(me string) *SendRequest {
			return &SendRequest{To: []string{"me@x"}, CC: []string{"carol@x"}, RecipientPubkeys: map[string]string{"me@x": me, "carol@x": carolPK}}
		},
		"bcc": func(me string) *SendRequest {
			return &SendRequest{To: []string{"me@x"}, BCC: []string{"carol@x"}, RecipientPubkeys: map[string]string{"me@x": me, "carol@x": carolPK}}
		},
		"other case": func(me string) *SendRequest {
			return &SendRequest{To: []string{"CAROL@X"}, RecipientPubkeys: map[string]string{"carol@x": carolPK}}
		},
		"claims my key": func(me string) *SendRequest {
			return &SendRequest{To: []string{"carol@x"}, RecipientPubkeys: map[string]string{"carol@x": me}}
		},
		"doubled in To": func(me string) *SendRequest {
			return &SendRequest{To: []string{"me@x", "carol@x", "Carol@x"}, RecipientPubkeys: map[string]string{"me@x": me, "carol@x": carolPK}}
		},
		"no key given": func(me string) *SendRequest {
			return &SendRequest{To: []string{"carol@x"}, RecipientPubkeys: map[string]string{"me@x": me}}
		},
		"doubled in key list": func(me string) *SendRequest {
			return &SendRequest{To: []string{"carol@x"}, RecipientPubkeys: map[string]string{"carol@x": carolPK, "Carol@x": me}}
		},
	} {
		if n := accepted(t, mk); n > 0 {
			t.Errorf("%s: accepted %d of 400", name, n)
		}
	}
	if n := accepted(t, func(me string) *SendRequest {
		return &SendRequest{To: []string{"Me@x"}, RecipientPubkeys: map[string]string{"me@x": me}}
	}); n != 400 {
		t.Errorf("mail to oneself: accepted only %d of 400", n)
	}
}
