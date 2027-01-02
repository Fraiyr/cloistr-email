package unit

import (
	"context"
	"fmt"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"github.com/stretchr/testify/assert"
)

func TestHeaderConstants(t *testing.T) {
	assert.Equal(t, "X-Nostr-Encrypted", encryption.HeaderNostrEncrypted)
	assert.Equal(t, "X-Nostr-Sender", encryption.HeaderNostrSender)
	assert.Equal(t, "X-Nostr-Recipient", encryption.HeaderNostrRecipient)
	assert.Equal(t, "X-Nostr-Algorithm", encryption.HeaderNostrAlgorithm)
	assert.Equal(t, "nip44", encryption.AlgorithmNIP44)
}

// MockKeyResolver implements encryption.KeyResolver for testing.
type MockKeyResolver struct {
	keys map[string]string
}

func NewMockKeyResolver() *MockKeyResolver {
	return &MockKeyResolver{keys: make(map[string]string)}
}

func (m *MockKeyResolver) SetKey(email, pubkey string) { m.keys[email] = pubkey }

func (m *MockKeyResolver) ResolvePubkey(ctx context.Context, email string) (string, error) {
	if pk, ok := m.keys[email]; ok {
		return pk, nil
	}
	return "", fmt.Errorf("key not found for %s", email)
}
