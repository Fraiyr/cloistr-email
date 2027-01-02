package integration

import (
	"context"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

var _ = context.Background

// getTestLogger returns a test logger
func getTestLogger(t *testing.T) *zap.Logger {
	logger, err := zap.NewDevelopment()
	require.NoError(t, err)
	return logger
}

// TestEmailStorageIntegration tests email CRUD operations with real PostgreSQL
func TestEmailStorageIntegration(t *testing.T) {
	dbURL := testdb.Fresh(t)
	logger := getTestLogger(t)
	defer func() { _ = logger.Sync() }()

	// Connect to database
	db, err := storage.NewPostgres(dbURL, logger)
	require.NoError(t, err, "Failed to connect to database")
	defer func() { _ = db.Close() }()

	ctx := context.Background()

	// Run migrations
	err = db.Migrate(ctx)
	require.NoError(t, err, "Failed to run migrations")

	// emails.mailbox_pubkey references mailboxes (migration 008).
	for _, pk := range []string{
		"0000000000000000000000000000000000000000000000000000000000000001",
		"0000000000000000000000000000000000000000000000000000000000000002",
		"0000000000000000000000000000000000000000000000000000000000000003",
		"0000000000000000000000000000000000000000000000000000000000000004",
	} {
		_, err := db.EnsureMailbox(ctx, pk)
		require.NoError(t, err, "Failed to ensure mailbox")
	}

	t.Run("create and retrieve email", func(t *testing.T) {
		email := &storage.Email{
			MailboxPubkey: "0000000000000000000000000000000000000000000000000000000000000001",
			FromAddress:   "alice@cloistr.xyz",
			ToAddress:     "bob@example.com",
			Subject:       "Test Email Subject",
			Body:          "Hello, this is a test email body.",
			IsEncrypted:   false,
			Direction:     "sent",
			Folder:        "sent",
			Status:        "active",
		}

		err := db.CreateEmail(ctx, email)
		require.NoError(t, err, "Failed to create email")
		require.NotEmpty(t, email.ID, "Email ID should be set after creation")

		// Retrieve the email
		retrieved, err := db.GetEmail(ctx, email.ID)
		require.NoError(t, err, "Failed to retrieve email")
		require.NotNil(t, retrieved, "Retrieved email should not be nil")

		assert.Equal(t, email.ID, retrieved.ID)
		assert.Equal(t, email.FromAddress, retrieved.FromAddress)
		assert.Equal(t, email.ToAddress, retrieved.ToAddress)
		assert.Equal(t, email.Subject, retrieved.Subject)
		assert.Equal(t, email.Body, retrieved.Body)
		assert.Equal(t, email.IsEncrypted, retrieved.IsEncrypted)
		assert.Equal(t, email.Direction, retrieved.Direction)

		// Clean up
		err = db.DeleteEmail(ctx, email.ID)
		assert.NoError(t, err, "Failed to delete email")
	})

	t.Run("create and retrieve encrypted email", func(t *testing.T) {
		senderNpub := "npub1sender0000000000000000000000000000000000000000000000000"
		recipientNpub := "npub1recipient0000000000000000000000000000000000000000000000"

		email := &storage.Email{
			MailboxPubkey: "0000000000000000000000000000000000000000000000000000000000000002",
			FromAddress:   "alice@cloistr.xyz",
			ToAddress:     "bob@cloistr.xyz",
			Subject:       "Encrypted Test Email",
			Body:          "AGVuY3J5cHRlZA==", // Simulated encrypted content
			IsEncrypted:   true,
			SenderNpub:    &senderNpub,
			RecipientNpub: &recipientNpub,
			Direction:     "sent",
			Folder:        "sent",
			Status:        "active",
		}

		err := db.CreateEmail(ctx, email)
		require.NoError(t, err, "Failed to create encrypted email")

		// Retrieve and verify encryption metadata
		retrieved, err := db.GetEmail(ctx, email.ID)
		require.NoError(t, err, "Failed to retrieve encrypted email")
		require.NotNil(t, retrieved)

		assert.True(t, retrieved.IsEncrypted, "Email should be marked as encrypted")
		require.NotNil(t, retrieved.SenderNpub, "Sender npub should be set")
		require.NotNil(t, retrieved.RecipientNpub, "Recipient npub should be set")
		assert.Equal(t, senderNpub, *retrieved.SenderNpub)
		assert.Equal(t, recipientNpub, *retrieved.RecipientNpub)

		// Clean up
		err = db.DeleteEmail(ctx, email.ID)
		assert.NoError(t, err)
	})

	t.Run("list emails with filters", func(t *testing.T) {
		userPubkey := "0000000000000000000000000000000000000000000000000000000000000003"

		// Create multiple emails
		for i := 0; i < 5; i++ {
			email := &storage.Email{
				MailboxPubkey: userPubkey,
				FromAddress:   "alice@cloistr.xyz",
				ToAddress:     "bob@example.com",
				Subject:       "List Test Email",
				Body:          "Test body",
				Direction:     "sent",
				Folder:        "sent",
				Status:        "active",
			}
			err := db.CreateEmail(ctx, email)
			require.NoError(t, err)
		}

		// List with filter
		filter := &storage.EmailFilter{
			Direction: "sent",
			Folder:    "sent",
		}
		opts := storage.ListOptions{
			Limit:  10,
			Offset: 0,
		}

		emails, total, err := db.ListEmails(ctx, userPubkey, filter, opts)
		require.NoError(t, err)
		assert.GreaterOrEqual(t, total, 5, "Should have at least 5 emails")
		assert.GreaterOrEqual(t, len(emails), 5, "Should return at least 5 emails")
	})

	t.Run("soft delete email", func(t *testing.T) {
		email := &storage.Email{
			MailboxPubkey: "0000000000000000000000000000000000000000000000000000000000000004",
			FromAddress:   "alice@cloistr.xyz",
			ToAddress:     "bob@example.com",
			Subject:       "Delete Test",
			Body:          "To be deleted",
			Direction:     "sent",
			Folder:        "sent",
			Status:        "active",
		}

		err := db.CreateEmail(ctx, email)
		require.NoError(t, err)

		// Delete
		err = db.DeleteEmail(ctx, email.ID)
		require.NoError(t, err)

		// Should not be retrievable
		retrieved, err := db.GetEmail(ctx, email.ID)
		assert.NoError(t, err) // No error, but email should be nil
		assert.Nil(t, retrieved, "Deleted email should not be retrievable")
	})
}

// TestEncryptionModeHandling tests different encryption modes
func TestEncryptionModeHandling(t *testing.T) {
	t.Run("none mode returns plaintext", func(t *testing.T) {
		mode := encryption.ModeNone
		assert.Equal(t, "none", string(mode))
	})

	t.Run("server mode constant", func(t *testing.T) {
		mode := encryption.ModeServerSide
		assert.Equal(t, "server", string(mode))
	})

	t.Run("client mode constant", func(t *testing.T) {
		mode := encryption.ModeClientSide
		assert.Equal(t, "client", string(mode))
	})
}

// TestNIP05CacheIntegration tests NIP-05 cache with real database
func TestNIP05CacheIntegration(t *testing.T) {
	dbURL := testdb.Fresh(t)
	logger := getTestLogger(t)
	defer func() { _ = logger.Sync() }()

	db, err := storage.NewPostgres(dbURL, logger)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	ctx := context.Background()
	err = db.Migrate(ctx)
	require.NoError(t, err)

	t.Run("cache NIP-05 lookup result", func(t *testing.T) {
		email := "alice@cloistr.xyz"
		npub := "npub1alice00000000000000000000000000000000000000000000000000"
		ttl := 24 * time.Hour

		err := db.CacheNIP05(ctx, email, &npub, ttl)
		require.NoError(t, err)

		// Retrieve from cache
		cached, err := db.GetCachedNIP05(ctx, email)
		require.NoError(t, err)
		require.NotNil(t, cached)

		assert.Equal(t, email, cached.Email)
		assert.NotNil(t, cached.Npub)
		assert.Equal(t, npub, *cached.Npub)
		assert.True(t, cached.Valid)
	})

	t.Run("cache negative result", func(t *testing.T) {
		email := "unknown@example.com"
		ttl := 1 * time.Hour

		err := db.CacheNIP05(ctx, email, nil, ttl)
		require.NoError(t, err)

		cached, err := db.GetCachedNIP05(ctx, email)
		require.NoError(t, err)
		require.NotNil(t, cached)

		assert.Equal(t, email, cached.Email)
		assert.Nil(t, cached.Npub)
	})
}
