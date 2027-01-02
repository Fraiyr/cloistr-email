// Package encryption holds what Mail's server knows about encrypted messages:
// the modes, the envelope of a file, and whose key an address has. The server
// itself encrypts and decrypts nothing.
package encryption

import "context"

// Header names for Nostr encryption metadata
const (
	HeaderNostrEncrypted = "X-Nostr-Encrypted"
	HeaderNostrSender    = "X-Nostr-Sender"
	HeaderNostrRecipient = "X-Nostr-Recipient"
	HeaderNostrAlgorithm = "X-Nostr-Algorithm"
	AlgorithmNIP44       = "nip44"

	// pubkeyLogTruncateLen is the length to truncate pubkeys to in log messages
	pubkeyLogTruncateLen = 16
)

// truncatePubkey safely truncates a pubkey for logging purposes
func truncatePubkey(pubkey string) string {
	if len(pubkey) <= pubkeyLogTruncateLen {
		return pubkey
	}
	return pubkey[:pubkeyLogTruncateLen] + "..."
}

// KeyResolver defines the interface for looking up Nostr pubkeys
type KeyResolver interface {
	// ResolvePubkey looks up the npub for an email address
	ResolvePubkey(ctx context.Context, email string) (string, error)
}
