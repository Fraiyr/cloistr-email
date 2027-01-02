package encryption

// EncryptionMode describes how a message was encrypted.
type EncryptionMode string

const (
	// ModeNone - no encryption
	ModeNone EncryptionMode = "none"

	// ModeClientSide - encrypted by the sender's browser. The server stores
	// ciphertext it cannot open.
	ModeClientSide EncryptionMode = "client"

	// ModeServerSide was encryption on our server with the sender's signer. It is
	// gone: nothing is sent this way any more. Stored messages may carry it, and
	// the reader's browser opens them.
	ModeServerSide EncryptionMode = "server"
)
