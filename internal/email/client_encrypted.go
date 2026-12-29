package email

import (
	"strings"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"github.com/nbd-wtf/go-nostr"
)

// clientCiphertext recognises text that only the reader's own key opens, and
// returns it in the form the browser expects with the key that encrypted it.
//
// Everything about a received message is the sender's claim, so the text itself
// must have the shape of ciphertext. Nothing here, and nothing that follows from
// it, makes the server decrypt anything: such a message opens in the browser.
func clientCiphertext(text, claimedSender string) (body, sender string, ok bool) {
	text = strings.TrimSpace(text)
	if s, isEnvelope := encryption.BodySender(text); isEnvelope {
		return text, s, true
	}
	// The older form names no sender, so it needs the header's.
	payload := strings.NewReplacer("\r", "", "\n", "").Replace(text)
	if encryption.IsNIP44Payload(payload) && nostr.IsValidPublicKey(claimedSender) {
		return payload, claimedSender, true
	}
	return "", "", false
}

// markClientEncrypted decides whether a received message is encrypted. The
// header alone is not enough: a message that says so but carries readable text
// is shown as the readable text it is.
func (m *ParsedMessage) markClientEncrypted() {
	claimed := m.IsEncrypted
	m.IsEncrypted = false
	if !claimed || m.HTMLBody != "" {
		return
	}
	if body, sender, ok := clientCiphertext(m.Body, m.EncryptedBy); ok {
		m.IsEncrypted, m.Body, m.EncryptedBy = true, body, sender
	}
}

// asReceived returns the message as it should have been stored. Received
// client-encrypted mail used to be recorded as plain text; it is recognised here
// when read, and the stored row is left as it is.
func asReceived(e *storage.Email) *storage.Email {
	if e.Direction != "received" || e.IsEncrypted || storedMode(e) != encryption.ModeNone || htmlOf(e) != "" {
		return e
	}
	body, sender, ok := clientCiphertext(e.Body, "")
	if !ok {
		return e
	}
	seen := *e
	mode := string(encryption.ModeClientSide)
	seen.IsEncrypted, seen.EncryptionMode, seen.Body, seen.SenderNpub = true, &mode, body, &sender
	return &seen
}
