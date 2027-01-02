package transport

import (
	"testing"
)

// The delivery result said Encrypted:true for every recipient of a
// pre-encrypted message, so a CC with no wrapped key was reported encrypted.
// It must be true only for recipients who can actually decrypt.
func TestDeliveredEncrypted_PreEncrypted(t *testing.T) {
	msg := &Message{
		IsPreEncrypted:      true,
		ToAddresses:         []string{"bob@x"},
		CCAddresses:         []string{"carol@x"},
		RecipientPubkeys:    map[string]string{"bob@x": "b", "carol@x": "c"},
		EncryptedRecipients: map[string]bool{"bob@x": true},
	}
	if !deliveredEncrypted(msg, "bob@x") {
		t.Error("To with a wrapped key must report encrypted")
	}
	if deliveredEncrypted(msg, "carol@x") {
		t.Error("CC with no wrapped key reported encrypted")
	}
}
