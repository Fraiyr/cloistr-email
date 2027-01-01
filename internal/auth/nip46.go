package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
	"github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip04"
	"github.com/nbd-wtf/go-nostr/nip44"
	"go.uber.org/zap"
)

// signerSessionEntry caches a signer-session token → pubkey resolution.
type signerSessionEntry struct {
	pubkey  string
	expires time.Time
}

// NIP46Handler manages NIP-46 authentication with nsecbunker
type NIP46Handler struct {
	relayURL     string
	sessionStore SessionStore
	logger       *zap.Logger

	// Client keypair (ephemeral, generated per-instance)
	clientPrivateKey string
	clientPublicKey  string

	// Active connections to bunkers
	mu          sync.RWMutex
	connections map[string]*BunkerConnection

	// Unified-auth: validate tokens against the Cloistr signer service.
	// Empty signerURL disables the fallback branch entirely.
	signerURL    string
	httpClient   *http.Client
	sessionMu    sync.RWMutex
	sessionCache map[string]signerSessionEntry

	// nostrConnectRelay is used for the signer-as-bunker bootstrap (Option D).
	// InitiateNostrConnect posts a nostrconnect:// URI to this relay and waits
	// for the signer to publish a kind-24133 ACK.
	nostrConnectRelay string
}

// SessionStore interface for managing sessions
type SessionStore interface {
	SaveSession(ctx context.Context, session *Session) error
	GetSession(ctx context.Context, sessionID string) (*Session, error)
	GetSessionByToken(ctx context.Context, token string) (*Session, error)
	DeleteSession(ctx context.Context, sessionID string) error
	SetNIP46Challenge(ctx context.Context, challengeID string, data *ChallengeData, ttl time.Duration) error
	GetNIP46Challenge(ctx context.Context, challengeID string) (*ChallengeData, error)
	DeleteNIP46Challenge(ctx context.Context, challengeID string) error
	// ConsumeNIP46Challenge atomically fetches AND deletes a challenge (Redis
	// GETDEL): the data is returned to exactly one caller, concurrent callers
	// get nil. Use as the one-time-use gate so a captured/replayed signed
	// challenge cannot mint more than one session (TOCTOU-free).
	ConsumeNIP46Challenge(ctx context.Context, challengeID string) (*ChallengeData, error)
}

// MaxSessionAge is how long after signing in a session may still be refreshed.
// It matches the lifetime of the signer's own token.
const MaxSessionAge = 30 * 24 * time.Hour

// Session represents an authenticated session
type Session struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"` // Nostr pubkey (hex)
	Email     string    `json:"email"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
	// SignedInAt is when the user signed in. Refreshing carries it over
	// unchanged. Zero on sessions stored before the field existed.
	SignedInAt time.Time `json:"signed_in_at"`
}

// ChallengeData stores challenge information for verification
type ChallengeData struct {
	Challenge        string `json:"challenge"`
	BunkerPubkey     string `json:"bunker_pubkey"`
	RelayURL         string `json:"relay_url"`
	ClientPrivateKey string `json:"client_private_key"`
	CreatedAt        int64  `json:"created_at"`
}

// BunkerConnection represents an active connection to a bunker
type BunkerConnection struct {
	BunkerPubkey     string
	UserPubkey       string
	RelayURL         string
	Secret           string
	ClientPrivateKey string
	Connected        bool
	LastActivity     time.Time
}

// BunkerURL represents a parsed bunker:// URL
type BunkerURL struct {
	BunkerPubkey string
	RelayURL     string
	Secret       string
}

// NIP46Request represents a NIP-46 JSON-RPC request
type NIP46Request struct {
	ID     string   `json:"id"`
	Method string   `json:"method"`
	Params []string `json:"params"`
}

// NIP46Response represents a NIP-46 JSON-RPC response
type NIP46Response struct {
	ID     string `json:"id"`
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// NewNIP46Handler creates a new NIP-46 auth handler
func NewNIP46Handler(
	relayURL string,
	sessionStore SessionStore,
	logger *zap.Logger,
) (*NIP46Handler, error) {
	logger.Info("Initializing NIP-46 auth handler", zap.String("relay_url", relayURL))

	// Generate ephemeral client keypair
	clientPrivateKey := generatePrivateKey()
	clientPubkey, err := nostr.GetPublicKey(clientPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("failed to derive public key: %w", err)
	}

	return &NIP46Handler{
		relayURL:         relayURL,
		sessionStore:     sessionStore,
		logger:           logger,
		clientPrivateKey: clientPrivateKey,
		clientPublicKey:  clientPubkey,
		connections:      make(map[string]*BunkerConnection),
		httpClient:       &http.Client{Timeout: 5 * time.Second},
		sessionCache:     make(map[string]signerSessionEntry),
	}, nil
}

// WithSignerURL configures the handler to fall back to the Cloistr signer
// service when a Redis session lookup misses.  Must be called before the
// handler is used; it is safe to call from main after construction.
// Setting an empty string disables the fallback (default behaviour).
func (h *NIP46Handler) WithSignerURL(signerURL string) {
	h.signerURL = signerURL
}

// WithNostrConnectRelay sets the relay used for the Option D signer-as-bunker
// bootstrap.  Must be called before InitiateNostrConnect is used; safe to call
// from main after construction.
func (h *NIP46Handler) WithNostrConnectRelay(relayURL string) {
	h.nostrConnectRelay = relayURL
}

// ParseBunkerURL parses a bunker:// URL
// Format: bunker://<bunker-pubkey>?relay=<wss://relay>&secret=<optional-secret>
func ParseBunkerURL(bunkerURL string) (*BunkerURL, error) {
	if !strings.HasPrefix(bunkerURL, "bunker://") {
		return nil, fmt.Errorf("%w: must start with bunker://", ErrInvalidBunkerURL)
	}

	// Remove the bunker:// prefix
	rest := strings.TrimPrefix(bunkerURL, "bunker://")

	// Split pubkey from query string
	parts := strings.SplitN(rest, "?", 2)
	if len(parts) < 2 {
		return nil, fmt.Errorf("%w: missing query parameters", ErrInvalidBunkerURL)
	}

	bunkerPubkey := parts[0]
	if len(bunkerPubkey) != 64 {
		return nil, fmt.Errorf("%w: pubkey must be 64 hex characters", ErrInvalidBunkerURL)
	}

	// Parse query parameters
	query, err := url.ParseQuery(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: malformed query parameters", ErrInvalidBunkerURL)
	}

	relayURL := query.Get("relay")
	if relayURL == "" {
		return nil, fmt.Errorf("%w: missing relay parameter", ErrInvalidBunkerURL)
	}

	return &BunkerURL{
		BunkerPubkey: bunkerPubkey,
		RelayURL:     relayURL,
		Secret:       query.Get("secret"),
	}, nil
}

// ErrInvalidBunkerURL is wrapped by every ParseBunkerURL error. Their texts are
// fixed and never quote the input.
var ErrInvalidBunkerURL = errors.New("invalid bunker URL")

// ValidateSession validates an existing session token.
//
// Primary path: Redis lookup (NIP-46 bunker and NIP-07 client-side sessions).
// Fallback path: when the Redis lookup misses AND signerURL is configured,
// the token is validated against the Cloistr signer /api/v1/users/me endpoint.
// A transient in-memory-cached Session is returned; it is never persisted to
// Redis so the existing write paths are untouched.
func (h *NIP46Handler) ValidateSession(ctx context.Context, token string) (*Session, error) {
	h.logger.Debug("Validating session token")

	session, err := h.sessionStore.GetSessionByToken(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("session lookup failed: %w", err)
	}
	if session != nil && session.ID == "" && session.Token != token {
		session = nil // a record without an ID belongs only to the token it names
	}
	if session == nil {
		// Redis miss — try the signer fallback if configured.
		if s := h.validateSignerSession(ctx, token); s != nil {
			return s, nil
		}
		return nil, fmt.Errorf("invalid session token")
	}

	// Check expiration
	if time.Now().After(session.ExpiresAt) {
		// Clean up expired session
		_ = h.sessionStore.DeleteSession(ctx, session.ID)
		return nil, fmt.Errorf("session expired")
	}

	return session, nil
}

// validateSignerSession forwards the token to the Cloistr signer service and,
// on success, returns a transient Session (not stored in Redis).  Results are
// cached in-memory for 2 minutes to avoid hammering the signer on every request.
// Returns nil when signerURL is empty or the signer rejects the token.
func (h *NIP46Handler) validateSignerSession(ctx context.Context, token string) *Session {
	if h.signerURL == "" || token == "" {
		return nil
	}

	cacheKey := token

	// Fast path: in-memory cache hit.
	h.sessionMu.RLock()
	if e, ok := h.sessionCache[cacheKey]; ok && time.Now().Before(e.expires) {
		h.sessionMu.RUnlock()
		now := time.Now()
		return &Session{
			UserID:    e.pubkey,
			Token:     token,
			ExpiresAt: e.expires,
			CreatedAt: now,
		}
	}
	h.sessionMu.RUnlock()

	// Call GET <signerURL>/api/v1/users/me with the token forwarded as both
	// an auth_token cookie and an Authorization: Bearer header.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.signerURL+"/api/v1/users/me", nil)
	if err != nil {
		h.logger.Warn("signer session: failed to build request", zap.Error(err))
		return nil
	}
	req.AddCookie(&http.Cookie{Name: "auth_token", Value: token})
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := h.httpClient.Do(req)
	if err != nil {
		h.logger.Warn("signer session: request failed", zap.Error(err))
		return nil
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var body struct {
		Pubkey string `json:"pubkey"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Pubkey == "" {
		h.logger.Warn("signer session: invalid response body", zap.Error(err))
		return nil
	}

	now := time.Now()
	expiry := now.Add(15 * time.Minute)

	// Populate in-memory cache.
	h.sessionMu.Lock()
	h.sessionCache[cacheKey] = signerSessionEntry{pubkey: body.Pubkey, expires: now.Add(2 * time.Minute)}
	h.sessionMu.Unlock()

	h.logger.Debug("signer session validated", zap.String("pubkey", body.Pubkey[:min(16, len(body.Pubkey))]+"..."))

	return &Session{
		UserID:    body.Pubkey,
		Token:     token,
		ExpiresAt: expiry,
		CreatedAt: now,
	}
}

// min returns the smaller of a and b (Go 1.21+ has this built-in; kept local
// for compatibility with Go 1.20 and earlier toolchains that may be in CI).
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// SignEvent signs a Nostr event using NIP-46 remote signing
func (h *NIP46Handler) SignEvent(ctx context.Context, userPubkey string, event *nostr.Event) error {
	h.logger.Debug("Signing event with NIP-46", zap.String("user_pubkey", userPubkey))

	// Get the connection for this user
	h.mu.RLock()
	conn, ok := h.connections[userPubkey]
	h.mu.RUnlock()

	if !ok || !conn.Connected {
		return encryption.ErrNoSignerConnection
	}

	// Connect to relay
	relay, err := nostr.RelayConnect(ctx, conn.RelayURL)
	if err != nil {
		return fmt.Errorf("failed to connect to relay: %w", err)
	}
	defer func() { _ = relay.Close() }()

	clientPubkey, _ := nostr.GetPublicKey(conn.ClientPrivateKey)

	// Prepare unsigned event for signing
	unsignedEvent := map[string]interface{}{
		"kind":       event.Kind,
		"content":    event.Content,
		"tags":       event.Tags,
		"created_at": event.CreatedAt,
	}
	unsignedJSON, _ := json.Marshal(unsignedEvent)

	// Create sign_event request
	requestID := generateRandomHex(16)
	request := NIP46Request{
		ID:     requestID,
		Method: "sign_event",
		Params: []string{string(unsignedJSON)},
	}

	requestJSON, _ := json.Marshal(request)

	// Encrypt
	conversationKey, _ := nip44.GenerateConversationKey(conn.ClientPrivateKey, conn.BunkerPubkey)
	encryptedContent, _ := nip44.Encrypt(string(requestJSON), conversationKey)

	// Create and sign the request event
	reqEvent := nostr.Event{
		Kind:      24133,
		PubKey:    clientPubkey,
		CreatedAt: nostr.Timestamp(time.Now().Unix()),
		Tags:      nostr.Tags{{"p", conn.BunkerPubkey}},
		Content:   encryptedContent,
	}
	if err := reqEvent.Sign(conn.ClientPrivateKey); err != nil {
		// Matches the checked idiom already used at lines 321 and 490.
		// An unsigned event is rejected by the relay, so swallowing this
		// turned a knowable signing fault into a 30s wait for a reply
		// that could never arrive.
		return fmt.Errorf("failed to sign request event: %w", err)
	}

	// Subscribe and publish
	sub, _ := relay.Subscribe(ctx, nostr.Filters{{
		Kinds:   []int{24133},
		Authors: []string{conn.BunkerPubkey},
		Tags:    nostr.TagMap{"p": []string{clientPubkey}},
		Since:   &reqEvent.CreatedAt,
	}})
	defer sub.Unsub()

	if err := relay.Publish(ctx, reqEvent); err != nil {
		// Fail fast. Without this we fall through to the wait below and report a
		// generic timeout ~30s later, hiding a cause that was knowable now.
		return fmt.Errorf("failed to publish request to relay: %w", err)
	}

	// Wait for response
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()

	for {
		select {
		case responseEvent := <-sub.Events:
			decrypted, err := nip44.Decrypt(responseEvent.Content, conversationKey)
			if err != nil {
				continue
			}

			var response NIP46Response
			if err := json.Unmarshal([]byte(decrypted), &response); err != nil {
				continue
			}

			if response.ID != requestID {
				continue
			}

			if response.Error != "" {
				return fmt.Errorf("bunker error: %w", logsafe.Foreign(response.Error))
			}

			// Parse the signed event
			var signedEvent nostr.Event
			if err := json.Unmarshal([]byte(response.Result), &signedEvent); err != nil {
				return fmt.Errorf("failed to parse signed event: %w", err)
			}

			// Copy signed fields back
			event.ID = signedEvent.ID
			event.PubKey = signedEvent.PubKey
			event.Sig = signedEvent.Sig

			return nil
		case <-timeout.C:
			return fmt.Errorf("timeout waiting for signature")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// EncryptContent encrypts content using NIP-44 via the bunker
func (h *NIP46Handler) EncryptContent(ctx context.Context, userPubkey string, recipientPubkey string, plaintext string) (string, error) {
	h.logger.Debug("Encrypting content via NIP-46",
		zap.String("user_pubkey", userPubkey),
		zap.String("recipient_pubkey", recipientPubkey))

	h.mu.RLock()
	conn, ok := h.connections[userPubkey]
	h.mu.RUnlock()

	if !ok || !conn.Connected {
		return "", encryption.ErrNoSignerConnection
	}

	relay, err := nostr.RelayConnect(ctx, conn.RelayURL)
	if err != nil {
		return "", fmt.Errorf("failed to connect to relay: %w", err)
	}
	defer func() { _ = relay.Close() }()

	clientPubkey, _ := nostr.GetPublicKey(conn.ClientPrivateKey)

	// Create nip44_encrypt request
	requestID := generateRandomHex(16)
	request := NIP46Request{
		ID:     requestID,
		Method: "nip44_encrypt",
		Params: []string{recipientPubkey, plaintext},
	}

	requestJSON, _ := json.Marshal(request)
	conversationKey, _ := nip44.GenerateConversationKey(conn.ClientPrivateKey, conn.BunkerPubkey)
	encryptedContent, _ := nip44.Encrypt(string(requestJSON), conversationKey)

	reqEvent := nostr.Event{
		Kind:      24133,
		PubKey:    clientPubkey,
		CreatedAt: nostr.Timestamp(time.Now().Unix()),
		Tags:      nostr.Tags{{"p", conn.BunkerPubkey}},
		Content:   encryptedContent,
	}
	if err := reqEvent.Sign(conn.ClientPrivateKey); err != nil {
		// Matches the checked idiom already used at lines 321 and 490.
		// An unsigned event is rejected by the relay, so swallowing this
		// turned a knowable signing fault into a 30s wait for a reply
		// that could never arrive.
		return "", fmt.Errorf("failed to sign request event: %w", err)
	}

	sub, _ := relay.Subscribe(ctx, nostr.Filters{{
		Kinds:   []int{24133},
		Authors: []string{conn.BunkerPubkey},
		Tags:    nostr.TagMap{"p": []string{clientPubkey}},
		Since:   &reqEvent.CreatedAt,
	}})
	defer sub.Unsub()

	if err := relay.Publish(ctx, reqEvent); err != nil {
		// Fail fast. Without this we fall through to the wait below and report a
		// generic timeout ~30s later, hiding a cause that was knowable now.
		return "", fmt.Errorf("failed to publish request to relay: %w", err)
	}

	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()

	for {
		select {
		case responseEvent := <-sub.Events:
			decrypted, err := nip44.Decrypt(responseEvent.Content, conversationKey)
			if err != nil {
				continue
			}

			var response NIP46Response
			if err := json.Unmarshal([]byte(decrypted), &response); err != nil {
				continue
			}

			if response.ID == requestID {
				if response.Error != "" {
					return "", fmt.Errorf("bunker error: %w", logsafe.Foreign(response.Error))
				}
				return response.Result, nil
			}
		case <-timeout.C:
			return "", fmt.Errorf("timeout waiting for encryption")
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// DecryptContent decrypts content using NIP-44 via the bunker
func (h *NIP46Handler) DecryptContent(ctx context.Context, userPubkey string, senderPubkey string, ciphertext string) (string, error) {
	h.logger.Debug("Decrypting content via NIP-46",
		zap.String("user_pubkey", userPubkey),
		zap.String("sender_pubkey", senderPubkey))

	h.mu.RLock()
	conn, ok := h.connections[userPubkey]
	h.mu.RUnlock()

	if !ok || !conn.Connected {
		return "", encryption.ErrNoSignerConnection
	}

	relay, err := nostr.RelayConnect(ctx, conn.RelayURL)
	if err != nil {
		return "", fmt.Errorf("failed to connect to relay: %w", err)
	}
	defer func() { _ = relay.Close() }()

	clientPubkey, _ := nostr.GetPublicKey(conn.ClientPrivateKey)

	// Create nip44_decrypt request
	requestID := generateRandomHex(16)
	request := NIP46Request{
		ID:     requestID,
		Method: "nip44_decrypt",
		Params: []string{senderPubkey, ciphertext},
	}

	requestJSON, _ := json.Marshal(request)
	conversationKey, _ := nip44.GenerateConversationKey(conn.ClientPrivateKey, conn.BunkerPubkey)
	encryptedContent, _ := nip44.Encrypt(string(requestJSON), conversationKey)

	reqEvent := nostr.Event{
		Kind:      24133,
		PubKey:    clientPubkey,
		CreatedAt: nostr.Timestamp(time.Now().Unix()),
		Tags:      nostr.Tags{{"p", conn.BunkerPubkey}},
		Content:   encryptedContent,
	}
	if err := reqEvent.Sign(conn.ClientPrivateKey); err != nil {
		// Matches the checked idiom already used at lines 321 and 490.
		// An unsigned event is rejected by the relay, so swallowing this
		// turned a knowable signing fault into a 30s wait for a reply
		// that could never arrive.
		return "", fmt.Errorf("failed to sign request event: %w", err)
	}

	sub, _ := relay.Subscribe(ctx, nostr.Filters{{
		Kinds:   []int{24133},
		Authors: []string{conn.BunkerPubkey},
		Tags:    nostr.TagMap{"p": []string{clientPubkey}},
		Since:   &reqEvent.CreatedAt,
	}})
	defer sub.Unsub()

	if err := relay.Publish(ctx, reqEvent); err != nil {
		return "", fmt.Errorf("failed to publish request to relay: %w", err)
	}

	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()

	for {
		select {
		case responseEvent := <-sub.Events:
			decrypted, err := nip44.Decrypt(responseEvent.Content, conversationKey)
			if err != nil {
				continue
			}

			var response NIP46Response
			if err := json.Unmarshal([]byte(decrypted), &response); err != nil {
				continue
			}

			if response.ID == requestID {
				if response.Error != "" {
					return "", fmt.Errorf("bunker error: %w", logsafe.Foreign(response.Error))
				}
				return response.Result, nil
			}
		case <-timeout.C:
			return "", fmt.Errorf("timeout waiting for decryption")
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// GetUserPublicKey returns the user's public key (same as userID in Nostr)
func (h *NIP46Handler) GetUserPublicKey(ctx context.Context, userID string) (string, error) {
	return userID, nil
}

// Logout invalidates a session and disconnects from bunker.
//
// A signer token has no stored session, so no ID: only what this process
// remembers about it is dropped, and its next use asks the signer again.
func (h *NIP46Handler) Logout(ctx context.Context, session *Session) error {
	h.logger.Debug("Logging out session")

	h.mu.Lock()
	delete(h.connections, session.UserID)
	h.mu.Unlock()

	h.sessionMu.Lock()
	delete(h.sessionCache, session.Token)
	h.sessionMu.Unlock()

	if session.ID == "" {
		return nil
	}
	return h.sessionStore.DeleteSession(ctx, session.ID)
}

// HasBunkerConnection reports whether the user has a live, connected bunker
// session.  Thread-safe; safe to call from any goroutine.
func (h *NIP46Handler) HasBunkerConnection(userPubkey string) bool {
	h.mu.RLock()
	conn := h.connections[userPubkey]
	h.mu.RUnlock()
	return conn != nil && conn.Connected
}

// InitiateNostrConnect creates an ephemeral keypair, builds a nostrconnect://
// URI, persists the bootstrap state in Redis (TTL 90s), and starts a
// background goroutine that listens on the relay for the signer's ACK.
//
// Crypto flow:
//   - clientPrivKey is a fresh random secp256k1 scalar (nostr.GeneratePrivateKey)
//   - The signer ACK is a kind-24133 event signed by userPubkey and p-tagged to
//     clientPubkey.  Its content is NIP-44 encrypted using the conversation key
//     derived as: nip44.GenerateConversationKey(userPubkey, clientPrivKey)
//     i.e. ECDH(clientPrivKey * G_userPubkey) — our private key against the
//     user's public key.
//   - NIP-04 is tried as a fallback if NIP-44 decryption fails (same pattern as
//     below).
//   - The JSON-RPC result field is accepted when it equals the secret or is
//     "ack"/"pong".
//
// Returns (uri, nonce, nil) immediately; the goroutine completes asynchronously.
func (h *NIP46Handler) InitiateNostrConnect(ctx context.Context, userPubkey, relayURL, appName string) (uri string, nonce string, err error) {
	h.logger.Debug("InitiateNostrConnect",
		zap.String("user_pubkey", userPubkey[:min(16, len(userPubkey))]+"..."),
		zap.String("relay_url", relayURL))

	// Generate ephemeral keypair for this bootstrap attempt.
	clientPrivKey := generatePrivateKey()
	clientPubkey, err := nostr.GetPublicKey(clientPrivKey)
	if err != nil {
		return "", "", fmt.Errorf("failed to derive client public key: %w", err)
	}

	// Generate random secret (carried in the URI, echoed back in the ACK).
	secret := generateRandomHex(16)

	// Generate single-use nonce that keys the Redis bootstrap state.
	nonce = generateRandomHex(16)

	// Build the nostrconnect:// URI.
	uri = "nostrconnect://" + clientPubkey +
		"?relay=" + url.QueryEscape(relayURL) +
		"&secret=" + secret +
		"&name=" + url.QueryEscape(appName)

	// Persist bootstrap state under key "nc:<nonce>" with a 90s TTL.
	// We reuse ChallengeData: BunkerPubkey carries userPubkey (the signer
	// signs as the user's key), Challenge carries the secret.
	bootstrapData := &ChallengeData{
		Challenge:        secret,
		BunkerPubkey:     userPubkey,
		RelayURL:         relayURL,
		ClientPrivateKey: clientPrivKey,
		CreatedAt:        time.Now().Unix(),
	}
	if err := h.sessionStore.SetNIP46Challenge(ctx, "nc:"+nonce, bootstrapData, 90*time.Second); err != nil {
		return "", "", fmt.Errorf("failed to persist nostrconnect bootstrap state: %w", err)
	}

	// Launch background goroutine — NOT tied to the request context.
	bgCtx, bgCancel := context.WithTimeout(context.Background(), 90*time.Second)
	go func() {
		defer bgCancel()
		h.awaitNostrConnectACK(bgCtx, nonce, userPubkey, relayURL, clientPrivKey, clientPubkey, secret)
	}()

	return uri, nonce, nil
}

// awaitNostrConnectACK is the background goroutine body for InitiateNostrConnect.
// It connects to the relay, subscribes for the signer's ACK event, validates it,
// and on success writes the connection into h.connections.
func (h *NIP46Handler) awaitNostrConnectACK(
	ctx context.Context,
	nonce, userPubkey, relayURL, clientPrivKey, clientPubkey, secret string,
) {
	logger := h.logger.With(
		zap.String("user_pubkey", userPubkey[:min(16, len(userPubkey))]+"..."),
	)

	relay, err := nostr.RelayConnect(ctx, relayURL)
	if err != nil {
		logger.Warn("nostrconnect: failed to connect to relay", zap.Error(err))
		h.cleanupBootstrapState(nonce)
		return
	}
	defer func() { _ = relay.Close() }()

	now := nostr.Timestamp(time.Now().Unix())
	sub, err := relay.Subscribe(ctx, nostr.Filters{
		{
			Kinds:   []int{24133},
			Authors: []string{userPubkey},
			Tags:    nostr.TagMap{"p": []string{clientPubkey}},
			Since:   &now,
		},
	})
	if err != nil {
		logger.Warn("nostrconnect: failed to subscribe", zap.Error(err))
		h.cleanupBootstrapState(nonce)
		return
	}
	defer sub.Unsub()

	// NIP-44 conversation key: our clientPrivKey against the user's public key.
	// nip44.GenerateConversationKey(pub, sk) — pubkey first, privkey second.
	conversationKey, err := nip44.GenerateConversationKey(userPubkey, clientPrivKey)
	if err != nil {
		logger.Warn("nostrconnect: failed to generate conversation key", zap.Error(err))
		h.cleanupBootstrapState(nonce)
		return
	}

	for {
		select {
		case ev, ok := <-sub.Events:
			if !ok {
				logger.Warn("nostrconnect: subscription closed before ACK")
				h.cleanupBootstrapState(nonce)
				return
			}

			// Verify the event signature.
			sigOK, sigErr := ev.CheckSignature()
			if sigErr != nil || !sigOK {
				logger.Warn("nostrconnect: event has invalid signature, skipping")
				continue
			}

			// Decrypt with NIP-44, fall back to NIP-04.
			decrypted, decErr := nip44.Decrypt(ev.Content, conversationKey)
			if decErr != nil {
				sharedSecret, ssErr := nip04.ComputeSharedSecret(clientPrivKey, userPubkey)
				if ssErr != nil {
					logger.Warn("nostrconnect: failed to compute NIP-04 shared secret, skipping event")
					continue
				}
				decrypted, decErr = nip04.Decrypt(ev.Content, sharedSecret)
				if decErr != nil {
					logger.Warn("nostrconnect: failed to decrypt event content, skipping")
					continue
				}
			}

			var response NIP46Response
			if jsonErr := json.Unmarshal([]byte(decrypted), &response); jsonErr != nil {
				logger.Warn("nostrconnect: failed to parse JSON-RPC response, skipping")
				continue
			}

			// Accept as ACK when: result equals our secret, or "ack", or "pong".
			result := response.Result
			if result != secret && result != "ack" && result != "pong" {
				if response.Error != "" {
					logger.Warn("nostrconnect: signer returned error")
				} else {
					logger.Warn("nostrconnect: unexpected result, not an ACK")
				}
				continue
			}

			// Success — register the connection.
			h.mu.Lock()
			h.connections[userPubkey] = &BunkerConnection{
				// BunkerPubkey == userPubkey: the signer signs as the user's key.
				BunkerPubkey:     userPubkey,
				UserPubkey:       userPubkey,
				RelayURL:         relayURL,
				ClientPrivateKey: clientPrivKey,
				Connected:        true,
				LastActivity:     time.Now(),
			}
			h.mu.Unlock()

			h.cleanupBootstrapState(nonce)
			logger.Info("nostrconnect: bunker connection established via signer ACK")
			return

		case <-ctx.Done():
			logger.Warn("nostrconnect: timed out waiting for signer ACK")
			h.cleanupBootstrapState(nonce)
			return
		}
	}
}

// cleanupBootstrapState removes the Redis nostrconnect bootstrap key.
// Errors are logged and swallowed — the key has a TTL so it will expire anyway.
func (h *NIP46Handler) cleanupBootstrapState(nonce string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.sessionStore.DeleteNIP46Challenge(cleanupCtx, "nc:"+nonce); err != nil {
		h.logger.Debug("nostrconnect: failed to clean up bootstrap state", zap.Error(err))
	}
}

// Helper functions

func generatePrivateKey() string {
	return nostr.GeneratePrivateKey()
}

func generateRandomHex(length int) string {
	bytes := make([]byte, length)
	rand.Read(bytes)
	return hex.EncodeToString(bytes)
}
