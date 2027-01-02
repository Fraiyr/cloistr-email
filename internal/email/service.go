// Package email provides the core email service that coordinates
// identity validation, encryption, storage, and transport.
package email

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
	"github.com/google/uuid"
	"slices"
	"strings"
	"sync"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blobseal"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/metrics"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// SendRequest contains everything needed to send an email
type SendRequest struct {
	// SenderNpub is the sender's Nostr public key (hex)
	SenderNpub string

	// From optionally selects which owned address to send as. Empty means the
	// sender's primary address. Must be an active address SenderNpub owns.
	From string

	// Recipients
	To  []string
	CC  []string
	BCC []string

	// Content
	Subject  string
	Body     string
	HTMLBody string

	// Encryption
	EncryptionMode   encryption.EncryptionMode
	PreEncryptedBody string // For NIP-07 client-side encryption
	RecipientPubkeys map[string]string

	// Threading
	InReplyTo  string
	References []string

	// Transport preference (optional)
	PreferredTransport transport.TransportType

	// Attachments to store on Blossom (optional)
	Attachments []AttachmentInput
}

// AttachmentInput is a single outgoing attachment to be offloaded to Blossom.
type AttachmentInput struct {
	Filename    string
	ContentType string
	// Data is the raw attachment bytes. For server-side mode it is encrypted
	// at rest before upload; for client-side mode it is treated as already
	// ciphertext; for no-encryption mode it is uploaded as-is.
	Data []byte
	// UploadAuth is the sender's own signed Blossom upload authorization for
	// Data (client-side mode only).
	UploadAuth *nostr.Event
}

// SendResult contains the result of a send operation
type SendResult struct {
	Success   bool
	MessageID string
	EmailID   string // Database ID

	// Per-recipient results
	Recipients []RecipientSendResult

	// FilesNotKept is how many files went out but are missing from the
	// sender's copy in Sent.
	FilesNotKept int

	// SentCopyMissing: the message went out but is not in Sent.
	SentCopyMissing bool

	Error string
}

// RecipientSendResult contains status for a single recipient
type RecipientSendResult struct {
	Email     string
	Success   bool
	Encrypted bool
	Unknown   bool // not confirmed: it may have arrived
	Waiting   bool // not delivered yet: Mail keeps trying
	Error     string
}

// Service coordinates email operations
type Service struct {
	identitySvc   *identity.Service
	transportMgr  *transport.Manager
	encryptionSvc *encryption.EncryptionService
	db            *storage.PostgreSQL
	logger        *zap.Logger

	// Blossom storage (optional; attachments are offloaded here when set)
	blossomServers    []blossom.Server
	blossomRedundancy int

	// sealer and serviceAuth store unencrypted-mode attachments on Blossom
	// sealed under the attachment KEK and signed by Mail's service key. Without
	// them such attachments are not offloaded at all, never sent as plaintext.
	sealer      *blobseal.Sealer
	serviceAuth blossom.AuthSigner

	// sendGate enforces tier send-rights, per-account send state, and outbound
	// rate limits. Nil disables enforcement (self-hosted / tests).
	sendGate *SendGate

	// queue tries recipients again whose server asked for it, and the abuse
	// ladder holds/releases it per account. Nil: the sender has to try again.
	queue *transport.OutboundQueue

	// sendLog counts sends for the abuse watch. Nil: nobody counts.
	sendLog SendLog
}

// SendLog counts what was handed to other mail servers. It is never told to
// whom, or what.
type SendLog interface {
	RecordSend(ctx context.Context, senderPubkey, messageID string, recipients, refused int) error
}

// WithSendLog counts sends in l. Returns the service for chaining.
func (s *Service) WithSendLog(l SendLog) *Service {
	s.sendLog = l
	return s
}

// countSend records a send in the background: the sender must not wait for it,
// and a send is not undone because it could not be counted.
func (s *Service) countSend(ctx context.Context, sender, messageID string, result *transport.DeliveryResult) {
	if s.sendLog == nil || result == nil || len(result.Recipients) == 0 {
		return
	}
	refused := 0
	for _, r := range result.Recipients {
		if transport.Refused(r.Error) {
			refused++
		}
	}
	recipients := len(result.Recipients)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	go func() {
		defer cancel()
		if err := s.sendLog.RecordSend(ctx, sender, messageID, recipients, refused); err != nil {
			s.logger.Warn("A send was not counted", zap.Error(err))
		}
	}()
}

// WithQueue enables durable outbound queueing. Returns the service for chaining.
func (s *Service) WithQueue(q *transport.OutboundQueue) *Service {
	s.queue = q
	return s
}

// DB returns the underlying storage.PostgreSQL so thread-specific callers (the
// API thread handlers) can call thread-only methods directly.
func (s *Service) DB() *storage.PostgreSQL { return s.db }

// ResolveMailboxPubkey returns the mailbox pubkey for a user npub. In this
// service the mailbox pubkey IS the user's npub; this method is provided as an
// explicit API boundary so callers never hard-code that assumption.
func (s *Service) ResolveMailboxPubkey(_ context.Context, userNpub string) (string, error) {
	return userNpub, nil
}

// HoldSender parks a sender's undelivered mail (suspend-ladder hold rung).
func (s *Service) HoldSender(ctx context.Context, pubkey string) (int64, error) {
	if s.queue == nil {
		return 0, nil
	}
	return s.queue.HoldForSender(ctx, pubkey)
}

// ReleaseSender returns a sender's held mail to the delivery pool.
func (s *Service) ReleaseSender(ctx context.Context, pubkey string) (int64, error) {
	if s.queue == nil {
		return 0, nil
	}
	return s.queue.ReleaseForSender(ctx, pubkey)
}

// WithSendGate enables outbound abuse controls. Returns the service for chaining.
func (s *Service) WithSendGate(g *SendGate) *Service {
	s.sendGate = g
	return s
}

// WithBlossom enables Blossom attachment offload using the given servers and
// upload redundancy. Returns the service for chaining.
func (s *Service) WithBlossom(servers []blossom.Server, redundancy int) *Service {
	s.blossomServers = servers
	s.blossomRedundancy = redundancy
	return s
}

// WithAttachmentSealing lets the server store attachments it can read (the
// unencrypted mode) on Blossom: sealed under sealer's KEK and signed by auth,
// Mail's service key. Returns the service for chaining.
func (s *Service) WithAttachmentSealing(sealer *blobseal.Sealer, auth blossom.AuthSigner) *Service {
	s.sealer = sealer
	s.serviceAuth = auth
	return s
}

// ErrAttachmentNotSealable is returned when an unencrypted-mode attachment
// would have to go to Blossom without a sealer. It is skipped instead.
var ErrAttachmentNotSealable = errors.New("attachment sealing is not configured; not storing the file on Blossom")

// ErrEmailNotFound is returned when a mailbox has no such message. Any other
// error says nothing about whether it exists.
var ErrEmailNotFound = errors.New("email not found")

// ErrNotInTrash is returned when a permanent-delete or restore operation is
// attempted on a message that is not currently in Trash.
var ErrNotInTrash = errors.New("message is not in Trash")

// blossomEnabled reports whether attachment offload is configured.
func (s *Service) blossomEnabled() bool {
	return len(s.blossomServers) > 0 && s.encryptionSvc != nil
}

// NewService creates a new email service
func NewService(
	identitySvc *identity.Service,
	transportMgr *transport.Manager,
	encryptionSvc *encryption.EncryptionService,
	db *storage.PostgreSQL,
	logger *zap.Logger,
) *Service {
	return &Service{
		identitySvc:   identitySvc,
		transportMgr:  transportMgr,
		encryptionSvc: encryptionSvc,
		db:            db,
		logger:        logger,
	}
}

// Send sends an email with full validation and processing
func (s *Service) Send(ctx context.Context, req *SendRequest) (*SendResult, error) {
	sendStart := time.Now()
	result := &SendResult{}

	// 1. Resolve and authorize the send-from address. An explicit From must be
	// an address this pubkey owns (any active alias); empty falls back to
	// their primary address.
	senderAddr, err := s.identitySvc.ResolveFromAddress(ctx, req.SenderNpub, req.From)
	if err != nil {
		return nil, fmt.Errorf("sender validation failed: %w", err)
	}

	s.logger.Debug("Sender validated",
		zap.String("npub", req.SenderNpub[:16]+"..."))

	// 1b. Abuse controls: tier send-rights (anonymous = receive-only), account
	// send state (suspend ladder), and outbound rate limits. Checked before any
	// delivery work so a denied send costs nothing downstream.
	if s.sendGate != nil {
		recipients := len(req.To) + len(req.CC) + len(req.BCC)
		size := int64(len(req.Body) + len(req.HTMLBody) + len(req.PreEncryptedBody))
		for _, a := range req.Attachments {
			size += int64(len(a.Data))
		}
		if err := s.sendGate.Check(ctx, req.SenderNpub, recipients, size); err != nil {
			return nil, err
		}
	}

	var clientEncryptedFor map[string]bool
	// 1c. Client-side (end-to-end) mode promises the server never sees
	// plaintext. The body is checked above as required; attachments must be
	// ciphertext too, or they would be relayed in the outbound MIME and
	// uploaded to Blossom as readable files.
	if req.EncryptionMode == encryption.ModeClientSide {
		if err := checkClientBodyEncrypted(req.PreEncryptedBody); err != nil {
			return nil, err
		}
		if err := checkClientAttachmentsEncrypted(req.Attachments); err != nil {
			return nil, err
		}
		if err := checkClientUploadAuth(req.SenderNpub, req.Attachments, time.Now()); err != nil {
			return nil, err
		}
		if err := checkClientNoBCC(req); err != nil {
			return nil, err
		}
		covered, err := checkClientRecipientsCovered(req)
		if err != nil {
			return nil, err
		}
		clientEncryptedFor = covered
	}

	// 2. Resolve recipients for encryption capability
	allRecipients := make([]string, 0, len(req.To)+len(req.CC)+len(req.BCC))
	allRecipients = append(allRecipients, req.To...)
	allRecipients = append(allRecipients, req.CC...)
	allRecipients = append(allRecipients, req.BCC...)
	resolvedRecipients, err := s.identitySvc.ResolveRecipients(ctx, allRecipients)
	if err != nil {
		return nil, fmt.Errorf("recipient resolution failed: %w", err)
	}

	// Client mode: the key the client wrapped to must be the key this server
	// resolves for the address, or "encrypted" would be the client's word.
	if req.EncryptionMode == encryption.ModeClientSide {
		resolvedKeys := make(map[string]string, len(resolvedRecipients))
		for addr, r := range resolvedRecipients {
			if r != nil {
				resolvedKeys[addr] = r.Npub
			}
		}
		if err := checkClientKeysMatchResolved(req, resolvedKeys); err != nil {
			return nil, err
		}
	}

	// Merge resolved pubkeys with provided ones
	recipientPubkeys := make(map[string]string)
	for email, resolved := range resolvedRecipients {
		if resolved.Npub != "" {
			recipientPubkeys[email] = resolved.Npub
		}
	}
	// Client-provided pubkeys override
	for email, pubkey := range req.RecipientPubkeys {
		if pubkey != "" {
			recipientPubkeys[email] = pubkey
		}
	}

	// Server-side mode never falls back to plaintext: refuse what its one
	// encrypted body cannot cover before anything is sent.
	if req.EncryptionMode == encryption.ModeServerSide {
		if err := checkServerModeSendable(req, recipientPubkeys); err != nil {
			return nil, err
		}
	}

	// 3. Determine body content based on encryption mode
	body := req.Body
	isPreEncrypted := false

	switch req.EncryptionMode {
	case encryption.ModeClientSide:
		// NIP-07: client already encrypted
		if req.PreEncryptedBody == "" {
			return nil, fmt.Errorf("pre-encrypted body required for client-side encryption mode")
		}
		body = req.PreEncryptedBody
		isPreEncrypted = true
		s.logger.Debug("Using pre-encrypted body (NIP-07)")

	case encryption.ModeServerSide:
		// NIP-46: we'll encrypt via transport layer
		s.logger.Debug("Server-side encryption requested (NIP-46)")

	case encryption.ModeNone:
		// No encryption
		s.logger.Debug("Sending unencrypted")
	}

	// 4. Build transport message
	msg := &transport.Message{
		FromAddress:         senderAddr.Email,
		ToAddresses:         req.To,
		CCAddresses:         req.CC,
		BCCAddresses:        req.BCC,
		SenderPubkey:        req.SenderNpub,
		RecipientPubkeys:    recipientPubkeys,
		Subject:             outerSubject(req),
		Body:                body,
		HTMLBody:            req.HTMLBody,
		IsPreEncrypted:      isPreEncrypted,
		EncryptedRecipients: clientEncryptedFor,
		EncryptionRequested: req.EncryptionMode == encryption.ModeServerSide,
		InReplyTo:           req.InReplyTo,
		References:          req.References,
		PreferredTransport:  req.PreferredTransport,
		Attachments:         toTransportAttachments(req.Attachments),
	}

	// 5. Send via transport manager
	// The last fifth of the time is for keeping the Sent copy.
	deliverCtx, cancel := ctx, context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok {
		deliverCtx, cancel = context.WithTimeout(ctx, time.Until(deadline)*4/5)
	}
	deliveryResult, err := s.transportMgr.Send(deliverCtx, msg)
	cancel()
	// Also when nobody got it: mail to unknown addresses fails at once.
	s.countSend(ctx, req.SenderNpub, msg.MessageID, deliveryResult)
	waiting := s.keepForLater(ctx, req.SenderNpub, msg, deliveryResult)
	if len(waiting) > 0 {
		// It is on its way, also when nobody has it yet.
		deliveryResult.Success, deliveryResult.Error, err = true, nil, nil
	}
	if err != nil {
		// Record failure metrics
		metrics.EmailsSentTotal.WithLabelValues("smtp", "false", "failure").Inc()
		metrics.EmailSendDuration.WithLabelValues("smtp").Observe(time.Since(sendStart).Seconds())
		return nil, fmt.Errorf("delivery failed: %w", err)
	}

	result.Success = deliveryResult.Success
	result.MessageID = deliveryResult.MessageID

	// Convert recipient results
	for _, r := range deliveryResult.Recipients {
		rr := RecipientSendResult{
			Email:     r.Address,
			Success:   r.Success,
			Encrypted: r.Encrypted,
			Unknown:   r.Unknown,
			Waiting:   waiting[r.Address],
		}
		if r.Error != nil {
			var later bool
			if rr.Error, later = transport.Reason(r.Error); later && !rr.Waiting {
				rr.Error += "; sending it again later may work"
			}
		}
		result.Recipients = append(result.Recipients, rr)
	}

	// 6. Store in database
	if deliveryResult.Success {
		// Find recipient's user ID if they're internal
		recipientUserID := ""
		for _, addr := range req.To {
			if identity.ClassifyAddress(addr) == identity.AddressTypeInternal {
				// For internal recipients, they would receive via their own inbox
				// The email is stored for the sender's sent folder
				break
			}
		}

		// Compute the at-rest representation of the body for the sender's
		// stored copy. The transport `body` above is sent to recipients
		// (encrypted per-recipient by the transport for server-side mode);
		// the stored copy is encrypted independently so it never sits in
		// plaintext when encryption was requested.
		storedBody, storedMode := s.bodyAtRest(ctx, req)

		email := &storage.Email{
			MailboxPubkey:  req.SenderNpub,
			MessageID:      nonEmptyPtr(deliveryResult.MessageID),
			FromAddress:    senderAddr.Email,
			ToAddress:      req.To[0], // Primary recipient
			ToList:         nonEmptyPtr(strings.Join(req.To, ", ")),
			CC:             nonEmptyPtr(strings.Join(req.CC, ", ")),
			Subject:        outerSubject(req),
			Body:           storedBody,
			IsEncrypted:    storedMode != string(encryption.ModeNone),
			EncryptionMode: stringPtr(storedMode),
			SenderNpub:     stringPtr(req.SenderNpub),
			Direction:      "sent",
			Folder:         "sent",
			Status:         "active",
		}
		if req.InReplyTo != "" {
			email.InReplyTo = stringPtr(req.InReplyTo)
		}
		if len(req.References) > 0 {
			refs := strings.Join(req.References, " ")
			email.References = stringPtr(refs)
		}

		// The mailbox is keyed by the sender's pubkey; make sure it exists so
		// the emails FK resolves. Sender eligibility was already validated
		// against the shared addresses table above.
		if _, err := s.db.EnsureMailbox(ctx, req.SenderNpub); err != nil {
			s.logger.Warn("Failed to ensure sender mailbox",
				zap.Error(err), zap.String("pubkey", req.SenderNpub))
		}

		// Set recipient pubkey if available
		if pubkey, ok := recipientPubkeys[req.To[0]]; ok {
			email.RecipientNpub = stringPtr(pubkey)
		}

		if err := s.db.CreateEmail(ctx, email); err != nil {
			result.SentCopyMissing = true
			s.logger.Error("Failed to store sent email in database",
				zap.Error(err),
				zap.String("message_id", deliveryResult.MessageID))
			// Don't fail the send - email was delivered
		} else {
			result.EmailID = email.ID
			if s.blossomEnabled() && len(req.Attachments) > 0 {
				result.FilesNotKept = s.uploadAttachments(ctx, req.SenderNpub, req.EncryptionMode, email.ID, req.Attachments)
			}
		}

		// Store for recipient if internal
		_ = recipientUserID // TODO: Create copy for internal recipients
	}

	if deliveryResult.Error != nil {
		result.Error = deliveryResult.Error.Error()
	}

	// Record metrics
	encrypted := isPreEncrypted || req.EncryptionMode == encryption.ModeServerSide
	encryptedStr := "false"
	if encrypted {
		encryptedStr = "true"
	}
	statusStr := "failure"
	if result.Success {
		statusStr = "success"
	}
	metrics.EmailsSentTotal.WithLabelValues("smtp", encryptedStr, statusStr).Inc()
	metrics.EmailSendDuration.WithLabelValues("smtp").Observe(time.Since(sendStart).Seconds())

	s.logger.Info("Email send completed",
		zap.Bool("success", result.Success),
		zap.String("message_id", result.MessageID),
		zap.Int("recipient_count", len(result.Recipients)))

	return result, nil
}

// GetEmail retrieves an email with decryption handling. Opening received
// mail marks it read, and that is saved: the list and the unread badge read
// read_at from the database, not from this response.
func (s *Service) GetEmail(ctx context.Context, userNpub, emailID string) (*GetEmailResult, error) {
	return s.getEmail(ctx, userNpub, emailID, true)
}

// PeekEmail is GetEmail without marking the message read. The Inbox uses it
// to open protected subjects of messages the user has not opened.
func (s *Service) PeekEmail(ctx context.Context, userNpub, emailID string) (*GetEmailResult, error) {
	return s.getEmail(ctx, userNpub, emailID, false)
}

func (s *Service) getEmail(ctx context.Context, userNpub, emailID string, markRead bool) (*GetEmailResult, error) {
	// Validate user
	_, err := s.identitySvc.ValidateSender(ctx, userNpub)
	if err != nil {
		return nil, fmt.Errorf("user validation failed: %w", err)
	}

	// Get email — first try live rows, then also look in Trash so the message
	// page can open a deleted message.
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return nil, fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		// Not found among live rows; check Trash (scoped to this mailbox).
		email, err = s.db.GetEmailIncludingDeleted(ctx, userNpub, emailID)
		if err != nil {
			return nil, fmt.Errorf("failed to get email: %w", err)
		}
	}
	if email == nil {
		return nil, ErrEmailNotFound
	}

	// Verify ownership
	if email.MailboxPubkey != userNpub {
		return nil, ErrEmailNotFound // not theirs: say no more than that
	}
	email = asReceived(email)

	// Get sender pubkey from nullable field
	senderPubkey := ""
	if email.SenderNpub != nil {
		senderPubkey = *email.SenderNpub
	}

	// Get message ID from nullable field
	messageID := ""
	if email.MessageID != nil {
		messageID = *email.MessageID
	}

	inReplyTo := ""
	if email.InReplyTo != nil {
		inReplyTo = *email.InReplyTo
	}
	references := ""
	if email.References != nil {
		references = *email.References
	}
	cc := ""
	if email.CC != nil {
		cc = *email.CC
	}

	// SenderCheck only applies to received messages; never expose it on sent
	// mail (the user is their own sender, so the check is meaningless).
	senderCheck := ""
	if email.Direction == "received" {
		senderCheck = derefStr(email.SenderCheck)
	}

	result := &GetEmailResult{
		ID:              email.ID,
		ThreadID:        derefStr(email.ThreadID),
		SenderCheck:     senderCheck,
		MessageID:       messageID,
		InReplyTo:       inReplyTo,
		References:      references,
		From:            email.FromAddress,
		To:              toHeader(email),
		CC:              cc,
		Subject:         email.Subject,
		IsEncrypted:     email.IsEncrypted,
		SenderPubkey:    senderPubkey,
		Folder:          email.Folder,
		Status:          email.Status,
		Labels:          email.Labels,
		CreatedAt:       email.CreatedAt,
		DeletedAt:       email.DeletedAt,
		NostrVerified:   email.NostrVerified,
		NostrVerifiedAt: email.NostrVerifiedAt,
		Direction:       email.Direction,
	}

	if email.ReadAt != nil {
		result.ReadAt = email.ReadAt
	}

	// Fetch attachments (metadata only; no body decryption here)
	result.Attachments = s.attachmentsOf(ctx, email.ID)

	// Handle decryption using the shared body helper (same logic as GetThreadMessages).
	body, encBody, htmlBody, mode, reqDecrypt := s.fillBodyFields(ctx, email, emailID, userNpub, senderPubkey)
	result.EncryptionMode = mode
	result.HTMLBody = htmlBody
	result.Body = body
	result.EncryptedBody = encBody
	result.RequiresClientDecryption = reqDecrypt

	// Mark as read if incoming. MarkEmailAsRead writes read_at; UpdateEmail
	// does not, which is how opening mail once failed to stick.
	if markRead && email.Direction == "received" && email.ReadAt == nil {
		if err := s.db.MarkEmailAsRead(ctx, email.ID); err != nil {
			s.logger.Warn("Failed to mark email as read", zap.Error(err))
		} else {
			now := time.Now()
			result.ReadAt = &now
		}
	}

	s.waitingFor(ctx, userNpub, result)
	return result, nil
}

// toHeader is everyone the message was addressed to, or just the address it
// was delivered to when the list was not kept (rows older than migration 017).
func toHeader(email *storage.Email) string {
	if email.ToList != nil && *email.ToList != "" {
		return *email.ToList
	}
	return email.ToAddress
}

// attachmentsOf loads a message's attachment metadata. A failure is logged and
// the message is still returned.
func (s *Service) attachmentsOf(ctx context.Context, emailID string) []storage.Attachment {
	atts, err := s.db.GetAttachmentsByEmail(ctx, emailID)
	if err != nil {
		s.logger.Warn("Failed to load attachments", zap.String("email_id", emailID), zap.Error(err))
		return nil
	}
	out := make([]storage.Attachment, 0, len(atts))
	for _, a := range atts {
		if a != nil {
			out = append(out, *a)
		}
	}
	return out
}

// threadDecryptBudget bounds all server-side decryption for one conversation.
// Each message is a round trip to the user's signer (up to 10s when it does not
// answer); past the budget the rest are returned encrypted, as they are when no
// signer is connected.
var threadDecryptBudget = 15 * time.Second

// threadDecryptParallel is how many of those round trips run at once. The
// browser uses the same number for its own signer calls.
const threadDecryptParallel = 6

// threadBody is what fillBodyFields resolves for one message.
type threadBody struct {
	text, ciphertext, html string
	mode                   encryption.EncryptionMode
	clientDecrypts         bool
}

// htmlBodyFor returns the stored HTML version of an unencrypted message, or
// "" (encrypted messages never hand out stored HTML: it is not ciphertext the
// client can open, and nothing encrypted should be rendered unasked).
func htmlBodyFor(email *storage.Email, mode encryption.EncryptionMode) string {
	if email.HTMLBody == nil || email.IsEncrypted || mode != encryption.ModeNone {
		return ""
	}
	return *email.HTMLBody
}

// fillBodyFields resolves body, encrypted_body, html_body, encryption_mode and
// requires_client_decryption for a stored email row. It is called by both
// getEmail and GetThreadMessages so the two paths share one code path and
// cannot drift.
//
// emailRef is an opaque identifier used only in log messages (email ID or
// thread-message position). senderPubkey is "" when the row has no SenderNpub.
func (s *Service) fillBodyFields(
	ctx context.Context,
	email *storage.Email,
	emailRef string,
	userNpub string,
	senderPubkey string,
) (body, encryptedBody, htmlBody string, mode encryption.EncryptionMode, requiresClientDecryption bool) {
	mode = storedMode(email)
	htmlBody = htmlBodyFor(email, mode)

	switch mode {
	case encryption.ModeNone:
		body = email.Body

	case encryption.ModeClientSide:
		requiresClientDecryption = true
		encryptedBody = email.Body

	case encryption.ModeServerSide:
		if s.encryptionSvc == nil {
			requiresClientDecryption = true
			encryptedBody = email.Body
			return
		}
		decryptResult, err := s.encryptionSvc.DecryptForRecipient(ctx, &encryption.DecryptionRequest{
			Ciphertext:      email.Body,
			RecipientPubkey: userNpub,
			SenderPubkey:    senderPubkey,
			Mode:            encryption.ModeServerSide,
		})
		if err != nil {
			if errors.Is(err, encryption.ErrNoSignerConnection) {
				s.logger.Debug("No bunker connection — returning ciphertext for client decryption",
					zap.String("email_ref", emailRef))
			} else {
				s.logger.Warn("Server-side decryption failed",
					zap.String("email_ref", emailRef),
					zap.Error(err))
			}
			requiresClientDecryption = true
			encryptedBody = email.Body
		} else if decryptResult.RequiresClientDecryption {
			requiresClientDecryption = true
			encryptedBody = decryptResult.Ciphertext
		} else {
			body = decryptResult.Plaintext
		}
	}
	return
}

// OwnAddresses returns the user's active addresses, or none if they cannot be
// looked up: a reply can still be written, the user just sees more recipients.
func (s *Service) OwnAddresses(ctx context.Context, userNpub string) []string {
	addrs, err := s.db.GetAddressesByPubkey(ctx, userNpub)
	if err != nil {
		s.logger.Warn("Failed to look up the user's own addresses", zap.Error(err))
		return nil
	}
	var out []string
	for _, a := range addrs {
		if a.Active {
			out = append(out, a.Username+"@"+a.Domain)
		}
	}
	return out
}

// GetThreadMessages returns all messages in a thread for the given user, with
// body fields fully resolved (storedMode / htmlBodyFor / server-side decrypt
// if available), attachments populated, and SenderCheck suppressed on sent
// messages. Received messages are marked read unless peek is true.
func (s *Service) GetThreadMessages(ctx context.Context, userNpub, threadID string, peek bool) ([]*GetEmailResult, error) {
	mailboxPubkey, err := s.ResolveMailboxPubkey(ctx, userNpub)
	if err != nil || mailboxPubkey == "" {
		return nil, fmt.Errorf("failed to resolve mailbox")
	}

	messages, err := s.db.GetThreadMessages(ctx, mailboxPubkey, threadID)
	if err != nil {
		return nil, fmt.Errorf("failed to get thread messages: %w", err)
	}

	if !peek && len(messages) > 0 {
		if err := s.db.MarkThreadRead(ctx, mailboxPubkey, threadID); err != nil {
			s.logger.Warn("Failed to mark thread read", zap.Error(err))
		} else {
			// The rows were read before the mark: answer with what is true now.
			now := time.Now()
			for _, m := range messages {
				if m.Direction == "received" && m.ReadAt == nil {
					m.ReadAt = &now
				}
			}
		}
	}

	decryptCtx, cancel := context.WithTimeout(ctx, threadDecryptBudget)
	defer cancel()

	// Bodies first, a few at a time: only server-side decryption takes long.
	bodies := make([]threadBody, len(messages))
	slots := make(chan struct{}, threadDecryptParallel)
	var wg sync.WaitGroup
	for i := range messages {
		messages[i] = asReceived(messages[i])
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			msg, b := messages[i], &bodies[i]
			b.text, b.ciphertext, b.html, b.mode, b.clientDecrypts = s.fillBodyFields(decryptCtx, msg, msg.ID, userNpub, derefStr(msg.SenderNpub))
		}()
	}
	wg.Wait()

	results := make([]*GetEmailResult, 0, len(messages))
	for i, msg := range messages {
		b := bodies[i]

		// SenderCheck only for received messages.
		senderCheck := ""
		if msg.Direction == "received" {
			senderCheck = derefStr(msg.SenderCheck)
		}

		r := &GetEmailResult{
			ID:                       msg.ID,
			ThreadID:                 derefStr(msg.ThreadID),
			MessageID:                derefStr(msg.MessageID),
			InReplyTo:                derefStr(msg.InReplyTo),
			References:               derefStr(msg.References),
			From:                     msg.FromAddress,
			To:                       toHeader(msg),
			CC:                       derefStr(msg.CC),
			Subject:                  msg.Subject,
			Body:                     b.text,
			HTMLBody:                 b.html,
			EncryptedBody:            b.ciphertext,
			IsEncrypted:              msg.IsEncrypted,
			EncryptionMode:           b.mode,
			RequiresClientDecryption: b.clientDecrypts,
			SenderPubkey:             derefStr(msg.SenderNpub),
			Folder:                   msg.Folder,
			Labels:                   msg.Labels,
			CreatedAt:                msg.CreatedAt,
			ReadAt:                   msg.ReadAt,
			NostrVerified:            msg.NostrVerified,
			NostrVerifiedAt:          msg.NostrVerifiedAt,
			Attachments:              s.attachmentsOf(ctx, msg.ID),
			SenderCheck:              senderCheck,
			Direction:                msg.Direction,
		}
		results = append(results, r)
	}
	s.waitingFor(ctx, mailboxPubkey, results...)
	return results, nil
}

// GetEmailResult contains the result of retrieving an email
type GetEmailResult struct {
	// Waiting names who has not got a sent message.
	Waiting []transport.Waiting

	ID             string
	MessageID      string
	InReplyTo      string
	References     string // space-separated
	From           string
	To             string
	CC             string
	Subject        string
	Body           string // Plaintext if decrypted or unencrypted
	HTMLBody       string // HTML version, unencrypted messages only
	EncryptedBody  string // Ciphertext if requires client decryption
	IsEncrypted    bool
	EncryptionMode encryption.EncryptionMode

	RequiresClientDecryption bool
	SenderPubkey             string

	Folder    string
	Status    string
	Labels    []string
	CreatedAt time.Time
	ReadAt    *time.Time
	DeletedAt *time.Time

	// Attachments (lightweight list for the detail view header)
	Attachments []storage.Attachment

	// Nostr signature verification (RFC-002)
	NostrVerified   bool
	NostrVerifiedAt *time.Time

	// Direction: "sent" or "received" (needed by GetThreadV2 for new_participant logic).
	Direction string

	// Conversation (migration 015): the thread this message belongs to, and
	// the receipt-time sender check ("" when stored before 015).
	ThreadID    string
	SenderCheck string
}

// ListEmails retrieves a list of emails for a user
func (s *Service) ListEmails(ctx context.Context, userNpub string, filter *storage.EmailFilter, opts storage.ListOptions) ([]*storage.Email, int, error) {
	// The mailbox IS the pubkey — no identity lookup needed. An unprovisioned
	// pubkey simply has no rows, which naturally yields an empty inbox.
	emails, total, err := s.db.ListEmails(ctx, userNpub, filter, opts)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list emails: %w", err)
	}
	for i := range emails {
		emails[i] = asReceived(emails[i])
	}

	return emails, total, nil
}

// UnreadInboxCount returns how many unread messages the Inbox holds for
// userNpub. It reuses the Inbox list query (folder INBOX, not deleted,
// read_at NULL) so the badge can never disagree with the list.
func (s *Service) UnreadInboxCount(ctx context.Context, userNpub string) (int, error) {
	unread := true
	_, total, err := s.db.ListEmails(ctx, userNpub, &storage.EmailFilter{Folder: "INBOX", Unread: &unread}, storage.ListOptions{Limit: 1})
	if err != nil {
		return 0, fmt.Errorf("failed to count unread emails: %w", err)
	}
	return total, nil
}

// DeleteEmail soft-deletes an email, except drafts which are hard-deleted (they
// must never land in Trash so post-send cleanup does not litter it).
func (s *Service) DeleteEmail(ctx context.Context, userNpub, emailID string) error {

	// Get email to verify ownership
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}

	// Drafts are hard-deleted: they are transient work items, not messages.
	if email.Direction == "draft" {
		ok, err := s.db.HardDeleteDraft(ctx, userNpub, emailID)
		if err != nil {
			return fmt.Errorf("failed to delete draft: %w", err)
		}
		if !ok {
			return fmt.Errorf("email not found")
		}
		return nil
	}

	// Soft delete for all non-draft mail.
	return s.db.DeleteEmail(ctx, emailID)
}

// RestoreEmail moves a Trash message back to its original folder.
func (s *Service) RestoreEmail(ctx context.Context, userNpub, emailID string) error {
	ok, err := s.db.RestoreEmail(ctx, userNpub, emailID)
	if err != nil {
		return fmt.Errorf("restore email: %w", err)
	}
	if !ok {
		return ErrNotInTrash
	}
	return nil
}

// purgeBatch and purgeTime bound one DeleteForever call, so that its answer
// arrives in time. The caller repeats while Remaining is not 0.
const (
	purgeBatch = 50
	purgeTime  = 10 * time.Second
	// purgeOneTime is for one message, which is finished once begun.
	purgeOneTime = time.Minute
)

// PurgeRequest says what to delete for good.
type PurgeRequest struct {
	EmailID string // one message; empty for all of Trash
	// Before and Skip continue emptying Trash: the PurgeResult.Before of the
	// first call, and the messages kept so far.
	Before time.Time
	Skip   []string
	// Auths are Blossom delete authorizations signed by the user, one per file.
	Auths []*nostr.Event
}

// PurgeResult says what DeleteForever did.
type PurgeResult struct {
	Deleted   int      // messages gone for good
	Kept      []string // messages kept because a stored file could not be deleted
	Remaining int      // messages this call did not get to
	// Before is when emptying began. Mail deleted later is not part of it.
	Before time.Time
	// NeedAuth names stored files only the user can delete. When it is not
	// empty nothing was deleted: call again with an authorization for each.
	NeedAuth []string
}

// DeleteForever removes messages in Trash for good, one after the other: its
// stored files, then the message. A message whose file cannot be deleted is
// kept, or nobody would know the file is still there. If the caller goes away,
// the message in progress is finished and the rest stay as they are.
func (s *Service) DeleteForever(ctx context.Context, userNpub string, req PurgeRequest) (*PurgeResult, error) {
	res := &PurgeResult{Before: req.Before}
	if req.EmailID == "" && res.Before.IsZero() {
		now, err := s.db.Now(ctx)
		if err != nil {
			return nil, err
		}
		res.Before = now
	}
	messages, total, err := s.db.ListTrashFiles(ctx, userNpub, storage.TrashQuery{
		ID: req.EmailID, Before: res.Before, Skip: req.Skip, Limit: purgeBatch,
	})
	if err != nil {
		return nil, err
	}
	if req.EmailID != "" && len(messages) == 0 {
		return nil, ErrNotInTrash
	}

	signers := map[string]blossom.AuthSigner{}
	for _, m := range messages {
		for _, f := range m.Files {
			if f.Sealed {
				if s.serviceAuth != nil {
					signers[f.SHA256] = s.serviceAuth
				}
				continue
			}
			for _, ev := range req.Auths {
				if blossom.ValidateDeleteAuth(ev, userNpub, f.SHA256, time.Now()) == nil {
					signers[f.SHA256] = blossom.NewPresignedDeleteAuth(ev, f.SHA256)
				}
			}
			if signers[f.SHA256] == nil && !slices.Contains(res.NeedAuth, f.SHA256) {
				res.NeedAuth = append(res.NeedAuth, f.SHA256)
			}
		}
	}
	if len(res.NeedAuth) > 0 {
		return res, nil
	}

	began := time.Now()
	for i, m := range messages {
		if i > 0 && (ctx.Err() != nil || time.Since(began) > purgeTime) {
			res.Remaining = len(messages) - i
			break
		}
		gone, err := s.purgeOne(ctx, userNpub, m.ID, signers)
		switch {
		case err != nil:
			s.logger.Warn("Message kept in Trash: it could not be deleted with its files", zap.Error(err))
			res.Kept = append(res.Kept, m.ID)
		case gone:
			res.Deleted++
		case req.EmailID != "":
			return nil, ErrNotInTrash
		}
	}
	res.Remaining += total - len(messages)
	return res, nil
}

func (s *Service) purgeOne(ctx context.Context, userNpub, id string, signers map[string]blossom.AuthSigner) (bool, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), purgeOneTime)
	defer cancel()
	return s.db.PurgeMessage(ctx, userNpub, id, func(files []storage.TrashedFile) error {
		return s.deleteFiles(ctx, files, signers)
	})
}

// deleteFiles deletes stored files. One that is already gone counts as deleted.
func (s *Service) deleteFiles(ctx context.Context, files []storage.TrashedFile, signers map[string]blossom.AuthSigner) error {
	for _, f := range files {
		signer := signers[f.SHA256]
		if signer == nil {
			return errors.New("no key to delete the file with")
		}
		if err := blossom.NewClient(signer, s.logger).Delete(ctx, f.SHA256, s.blossomServers); err != nil {
			return err
		}
	}
	return nil
}

// DeleteDraft permanently removes a single draft owned by userNpub.
func (s *Service) DeleteDraft(ctx context.Context, userNpub, draftID string) error {
	ok, err := s.db.HardDeleteDraft(ctx, userNpub, draftID)
	if err != nil {
		return fmt.Errorf("delete draft: %w", err)
	}
	if !ok {
		return ErrDraftNotFound
	}
	return nil
}

// ArchiveEmail moves an email to the archive folder.
func (s *Service) ArchiveEmail(ctx context.Context, userNpub, emailID string) error {
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}
	return s.db.MoveEmailToFolder(ctx, emailID, "archive")
}

// MarkEmailRead marks a single email as read (idempotent).
func (s *Service) MarkEmailRead(ctx context.Context, userNpub, emailID string) error {
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}
	return s.db.MarkEmailAsRead(ctx, emailID)
}

// MarkEmailUnread marks a single email as unread.
func (s *Service) MarkEmailUnread(ctx context.Context, userNpub, emailID string) error {
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}
	return s.db.MarkEmailAsUnread(ctx, emailID)
}

// ToggleStar adds or removes the "\\Starred" label on an email.
func (s *Service) ToggleStar(ctx context.Context, userNpub, emailID string, star bool) error {
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}
	const starredLabel = `\Starred`
	if star {
		return s.db.AddEmailLabel(ctx, emailID, starredLabel)
	}
	return s.db.RemoveEmailLabel(ctx, emailID, starredLabel)
}

// AddLabel adds a user-defined label to an email.
func (s *Service) AddLabel(ctx context.Context, userNpub, emailID, label string) error {
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}
	return s.db.AddEmailLabel(ctx, emailID, label)
}

// RemoveLabel removes a label from an email.
func (s *Service) RemoveLabel(ctx context.Context, userNpub, emailID, label string) error {
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}
	return s.db.RemoveEmailLabel(ctx, emailID, label)
}

// MoveEmail moves an email to a different folder.
func (s *Service) MoveEmail(ctx context.Context, userNpub, emailID, folder string) error {
	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		return fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return fmt.Errorf("access denied")
	}
	return s.db.MoveEmailToFolder(ctx, emailID, folder)
}

// BulkActionRequest describes a bulk operation on multiple emails.
type BulkActionRequest struct {
	IDs    []string
	Action string // read, unread, archive, delete, move, star, unstar
	Folder string // for "move" action
}

// BulkAction performs a bulk operation, enforcing ownership for each email.
func (s *Service) BulkAction(ctx context.Context, userNpub string, req *BulkActionRequest) error {
	if len(req.IDs) == 0 {
		return fmt.Errorf("no email IDs provided")
	}
	// Ownership check: load all emails and verify mailbox matches.
	// We do this in one pass before any writes.
	for _, id := range req.IDs {
		e, err := s.db.GetEmail(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to get email %s: %w", id, err)
		}
		if e == nil || e.MailboxPubkey != userNpub {
			return fmt.Errorf("access denied for email %s", id)
		}
	}

	switch req.Action {
	case "read":
		return s.db.BulkMarkRead(ctx, req.IDs)
	case "unread":
		return s.db.BulkMarkUnread(ctx, req.IDs)
	case "archive":
		return s.db.BulkArchive(ctx, req.IDs)
	case "delete":
		return s.db.BulkDelete(ctx, req.IDs)
	case "move":
		if req.Folder == "" {
			return fmt.Errorf("folder required for move action")
		}
		return s.db.BulkMoveToFolder(ctx, req.IDs, req.Folder)
	case "star":
		for _, id := range req.IDs {
			if err := s.db.AddEmailLabel(ctx, id, `\Starred`); err != nil {
				return err
			}
		}
		return nil
	case "unstar":
		for _, id := range req.IDs {
			if err := s.db.RemoveEmailLabel(ctx, id, `\Starred`); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown bulk action: %s", req.Action)
	}
}

// GetAttachmentResult is the decrypted (or client-decryptable) attachment.
type GetAttachmentResult struct {
	Filename    string
	ContentType string

	// Data holds the decrypted bytes for server-side / unencrypted attachments.
	Data []byte

	// Ciphertext + RequiresClientDecryption are set for client-side mode, where
	// only the recipient/sender can decrypt with their own key.
	Ciphertext               string
	RequiresClientDecryption bool
}

// GetAttachment fetches an attachment blob from Blossom and decrypts it
// according to the parent email's encryption mode. Ownership is enforced via
// the parent email.
func (s *Service) GetAttachment(ctx context.Context, userNpub, emailID, attachmentID string) (*GetAttachmentResult, error) {
	if !s.blossomEnabled() {
		return nil, fmt.Errorf("blossom storage is not configured")
	}

	email, err := s.db.GetEmail(ctx, emailID)
	if err != nil {
		return nil, fmt.Errorf("failed to get email: %w", err)
	}
	if email == nil {
		// Files of a message in Trash open too.
		if email, err = s.db.GetEmailIncludingDeleted(ctx, userNpub, emailID); err != nil {
			return nil, fmt.Errorf("failed to get email: %w", err)
		}
	}
	if email == nil {
		return nil, fmt.Errorf("email not found")
	}
	if email.MailboxPubkey != userNpub {
		return nil, fmt.Errorf("access denied")
	}

	atts, err := s.db.GetAttachmentsByEmail(ctx, emailID)
	if err != nil {
		return nil, fmt.Errorf("failed to get attachments: %w", err)
	}
	var att *storage.Attachment
	for _, a := range atts {
		if a.ID == attachmentID {
			att = a
			break
		}
	}
	if att == nil {
		return nil, fmt.Errorf("attachment not found")
	}
	if att.BlossomSHA256 == nil || *att.BlossomSHA256 == "" {
		return nil, fmt.Errorf("attachment has no Blossom reference")
	}

	authSigner := blossom.NewEventAuthSigner(userNpub, func(ctx context.Context, ev *nostr.Event) error {
		return s.encryptionSvc.SignEventForUser(ctx, userNpub, ev)
	})
	client := blossom.NewClient(authSigner, s.logger)
	blob, err := client.Download(ctx, *att.BlossomSHA256, s.blossomServers)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch attachment from Blossom: %w", err)
	}

	res := &GetAttachmentResult{Filename: att.Filename}
	if att.ContentType != nil {
		res.ContentType = *att.ContentType
	}

	// A blob the server sealed opens only with its wrapped key and the KEK.
	// Any failure is "no file": the stored bytes are never served instead.
	if att.BlobKey != nil {
		if s.sealer == nil {
			return nil, fmt.Errorf("attachment is sealed but sealing is not configured")
		}
		data, err := s.sealer.Open(*att.BlobKey, blob, att.ID)
		if err != nil {
			return nil, fmt.Errorf("attachment cannot be opened: %w", err)
		}
		if encryption.IsEncryptedAttachment(data) {
			// The sender encrypted the file for the reader before it was sealed
			// here: the browser opens the rest, and finds the real name inside.
			res.RequiresClientDecryption = true
			res.Ciphertext = string(data)
			return res, nil
		}
		res.Data = data
		return res, nil
	}

	switch storedMode(email) {
	case encryption.ModeClientSide:
		res.RequiresClientDecryption = true
		res.Ciphertext = string(blob)
	case encryption.ModeServerSide:
		senderPubkey := ""
		if email.SenderNpub != nil {
			senderPubkey = *email.SenderNpub
		}
		dec, err := s.encryptionSvc.DecryptForRecipient(ctx, &encryption.DecryptionRequest{
			Ciphertext:      string(blob),
			RecipientPubkey: userNpub,
			SenderPubkey:    senderPubkey,
			Mode:            encryption.ModeServerSide,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt attachment: %w", err)
		}
		if dec.RequiresClientDecryption {
			res.RequiresClientDecryption = true
			res.Ciphertext = dec.Ciphertext
			break
		}
		data, err := base64.StdEncoding.DecodeString(dec.Plaintext)
		if err != nil {
			return nil, fmt.Errorf("failed to decode attachment bytes: %w", err)
		}
		res.Data = data
	default:
		// Unencrypted-mode blobs are always sealed (above). One without a key
		// was not stored by this code and is refused rather than served raw.
		return nil, fmt.Errorf("attachment blob is not sealed; refusing to serve it")
	}
	return res, nil
}

// uploadAttachments stores the files of a sent message for the sender's own copy
// in Sent and records a row for each. The message is already delivered, with its
// files, so a file that cannot be stored does not undo it: its row is kept
// without content, which Sent shows as missing, and the number of such files is
// returned so that the sender is told.
func (s *Service) uploadAttachments(ctx context.Context, senderNpub string, mode encryption.EncryptionMode, emailID string, atts []AttachmentInput) int {
	notKept := 0
	for _, att := range atts {
		rec, kept := s.storeSentFile(ctx, senderNpub, mode, att)
		rec.EmailID = emailID
		// The time of the send may be over by now; the row says what is missing.
		rowCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := s.db.CreateAttachment(rowCtx, rec)
		cancel()
		if err != nil {
			s.logger.Warn("Failed to persist attachment record", zap.String("attachment_id", rec.ID), zap.Error(err))
		}
		if !kept || err != nil {
			notKept++
		}
	}
	return notKept
}

// storeSentFile encrypts one file (per the email's mode) and stores it on
// Blossom. It returns the row to record, and whether the content was stored.
// In client-side mode only the sender's own authorization can store a file.
func (s *Service) storeSentFile(ctx context.Context, senderNpub string, mode encryption.EncryptionMode, att AttachmentInput) (*storage.Attachment, bool) {
	size := int64(len(att.Data))
	contentType := att.ContentType
	rec := &storage.Attachment{
		// The row id is fixed before sealing (the key is bound to it), and is
		// what logs name: filenames are user content.
		ID:          uuid.New().String(),
		Filename:    att.Filename,
		ContentType: &contentType,
		SizeBytes:   &size,
	}
	fields := []zap.Field{zap.String("attachment_id", rec.ID), zap.Int64("size_bytes", size)}

	blob, key, err := s.attachmentBlob(ctx, senderNpub, mode, att, rec.ID)
	if err != nil {
		s.logger.Warn("Failed to prepare attachment for Blossom", append(fields, zap.Error(err))...)
		return rec, false
	}
	serverAuth := blossom.NewEventAuthSigner(senderNpub, func(ctx context.Context, ev *nostr.Event) error {
		return s.encryptionSvc.SignEventForUser(ctx, senderNpub, ev)
	})
	authSigner, ok := uploadAuthFor(mode, serverAuth, s.serviceAuth, att, blob)
	if !ok {
		s.logger.Info("Client did not authorize storing this attachment; delivered by mail only", fields...)
		return rec, false
	}
	uploadType := att.ContentType
	if key != "" {
		uploadType = sealedBlobContentType
	}
	desc, err := blossom.NewClient(authSigner, s.logger).Upload(ctx, blob, uploadType, s.blossomServers, s.blossomRedundancy)
	if err != nil {
		s.logger.Warn("Failed to upload attachment to Blossom", append(fields, zap.Error(err))...)
		return rec, false
	}

	url := ""
	if len(desc.Servers) > 0 {
		url = desc.Servers[0] + "/" + desc.SHA256
	}
	rec.BlossomSHA256, rec.BlossomURL = &desc.SHA256, &url
	if key != "" {
		rec.BlobKey = &key
	}
	return rec, true
}

// EncryptedSubjectPlaceholder is the only subject a client-side (end-to-end)
// message carries outside its ciphertext. The real subject travels inside the
// encrypted body as a protected header (see ui/src/lib/protected-headers.ts).
const EncryptedSubjectPlaceholder = "Encrypted message"

// outerSubject is the subject that goes on the wire and into storage. In
// client-side mode it is always the placeholder, whatever the client sent, so
// a client that still puts the real subject in the request cannot leak it into
// the outbound headers or the stored copy.
func outerSubject(req *SendRequest) string {
	if req.EncryptionMode == encryption.ModeClientSide {
		return EncryptedSubjectPlaceholder
	}
	return req.Subject
}

// ErrClientAttachmentNotEncrypted is returned when a client-side (end-to-end)
// send carries an attachment that is not a client-encrypted envelope.
var ErrClientAttachmentNotEncrypted = errors.New("client-side encryption requires every attachment to be encrypted by the client")

// checkClientAttachmentsEncrypted refuses a client-side send if any attachment
// is not a client-encrypted attachment envelope.
func checkClientAttachmentsEncrypted(atts []AttachmentInput) error {
	for _, a := range atts {
		if !encryption.IsEncryptedAttachment(a.Data) {
			return fmt.Errorf("%w: %w", ErrClientAttachmentNotEncrypted, logsafe.Foreign(a.Filename))
		}
	}
	return nil
}

// ErrClientBodyNotEncrypted is returned when a client-side send's body is not
// ciphertext: neither a body envelope nor (older format) a NIP-44 payload.
var ErrClientBodyNotEncrypted = errors.New("client-side encryption requires the body to be encrypted by the client")

// checkClientBodyEncrypted refuses a client-side body that is not ciphertext.
// Both the body envelope and the older NIP-44-to-recipient payload are
// accepted, so older clients keep working.
func checkClientBodyEncrypted(body string) error {
	if encryption.IsEncryptedBody(body) || encryption.IsNIP44Payload(body) {
		return nil
	}
	return ErrClientBodyNotEncrypted
}

// ErrClientRecipientNotEncrypted is returned when a client-side send leaves a
// recipient (To, CC or BCC) without a wrapped key: every recipient gets the
// same message, and one with no key could not open it.
var ErrClientRecipientNotEncrypted = errors.New("client-side encryption needs a key for every recipient")

// foldAddr is the form in which addresses (and hex keys) are compared: "Bob@x"
// and " bob@x" are the same mailbox.
func foldAddr(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// claimedKeys returns the key the client gives for each address. Both recipient
// checks read it, so they always judge the same key: an address given twice
// with different keys is refused rather than settled by map order.
func claimedKeys(req *SendRequest) (map[string]string, error) {
	keys := make(map[string]string, len(req.RecipientPubkeys))
	for a, pk := range req.RecipientPubkeys {
		addr, pk := foldAddr(a), foldAddr(pk)
		if have, ok := keys[addr]; ok && have != pk {
			return nil, fmt.Errorf("%w: two different keys for %s", ErrClientRecipientKeyMismatch, addr)
		}
		keys[addr] = pk
	}
	return keys, nil
}

// checkClientRecipientsCovered refuses a client-side send unless every
// recipient's pubkey (req.RecipientPubkeys) holds a wrapped key in the body
// envelope and in every attachment envelope, naming the recipients who do
// not. It returns the covered addresses, which is who can decrypt.
//
// The older NIP-44 body format is encrypted to a single recipient and does
// not say to whom, so it is accepted only for a single recipient with a key.
func checkClientRecipientsCovered(req *SendRequest) (map[string]bool, error) {
	var all []string
	seen := map[string]bool{}
	for _, list := range [][]string{req.To, req.CC, req.BCC} {
		for _, a := range list {
			if !seen[a] {
				seen[a] = true
				all = append(all, a)
			}
		}
	}
	keyByAddr, err := claimedKeys(req)
	if err != nil {
		return nil, err
	}
	pubkey := func(addr string) string { return keyByAddr[foldAddr(addr)] }

	bodyHolders, isEnvelope := encryption.BodyKeyHolders(req.PreEncryptedBody)
	if !isEnvelope {
		if len(all) != 1 || pubkey(all[0]) == "" {
			return nil, fmt.Errorf("%w: the older single-recipient body format cannot be read by %s",
				ErrClientRecipientNotEncrypted, strings.Join(all, ", "))
		}
		// Trust the one recipient's key for the body; attachments still say.
		bodyHolders = map[string]bool{pubkey(all[0]): true}
	}
	attHolders := make([]map[string]bool, 0, len(req.Attachments))
	for _, a := range req.Attachments {
		h, _ := encryption.AttachmentKeyHolders(a.Data) // shape already checked
		attHolders = append(attHolders, h)
	}

	covered := make(map[string]bool, len(all))
	var missing []string
	for _, addr := range all {
		pk := pubkey(addr)
		ok := pk != "" && bodyHolders[pk]
		for _, h := range attHolders {
			ok = ok && h[pk]
		}
		if ok {
			covered[addr] = true
		} else {
			missing = append(missing, addr)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: no key for %s", ErrClientRecipientNotEncrypted, strings.Join(missing, ", "))
	}
	return covered, nil
}

// ErrClientBCCUnsupported is returned for a client-side send with BCC
// recipients. Every recipient opens the same body envelope, whose key map is
// keyed by recipient pubkey, so wrapping to a BCC would show To and CC who was
// BCC'd. Refused until each BCC gets its own envelope.
var ErrClientBCCUnsupported = errors.New("BCC is not supported with end-to-end encryption yet: every recipient could see who was BCC'd")

func checkClientNoBCC(req *SendRequest) error {
	if len(req.BCC) > 0 {
		return ErrClientBCCUnsupported
	}
	return nil
}

// ErrClientRecipientKeyMismatch is returned when a client-side send names a
// recipient key the server cannot confirm is that recipient's.
var ErrClientRecipientKeyMismatch = errors.New("client-side encryption used a key that is not the recipient's")

// checkClientKeysMatchResolved refuses a client-side send unless the pubkey
// the client supplied for every To and CC address equals the one the server
// resolves for it (resolved: address -> hex pubkey, "" or absent if none),
// naming every recipient that does not. Without it a client could wrap to any
// key and still have the recipient reported as encrypted.
func checkClientKeysMatchResolved(req *SendRequest, resolved map[string]string) error {
	claimed, err := claimedKeys(req)
	if err != nil {
		return err
	}
	var bad []string
	for _, list := range [][]string{req.To, req.CC} {
		for _, addr := range list {
			want := foldAddr(resolved[addr])
			if want == "" || claimed[foldAddr(addr)] != want {
				bad = append(bad, addr)
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s", ErrClientRecipientKeyMismatch, strings.Join(bad, ", "))
	}
	return nil
}

// ErrInvalidUploadAuth is returned when a client-side send carries a Blossom
// upload authorization that is not the sender's own, valid one for the bytes.
var ErrInvalidUploadAuth = errors.New("attachment upload authorization is invalid")

// checkClientUploadAuth validates every client-signed upload authorization a
// client-side send carries, before anything is delivered, so a bad one is a
// clear 400 rather than a silently unstored attachment. Attachments without
// one are allowed: they are delivered by mail and not stored.
func checkClientUploadAuth(senderPubkey string, atts []AttachmentInput, now time.Time) error {
	for _, a := range atts {
		if a.UploadAuth == nil {
			continue
		}
		if err := blossom.ValidateUploadAuth(a.UploadAuth, senderPubkey, blossom.BlobHash(a.Data), now); err != nil {
			return fmt.Errorf("%w: %w: %w", ErrInvalidUploadAuth, logsafe.Foreign(a.Filename), logsafe.Opaque(err))
		}
	}
	return nil
}

// uploadAuthFor picks who authorizes storing an attachment. Client-side mode
// uses only the sender's own signed authorization (client-side signing: the
// server never signs for that user); without one the attachment is not
// stored. Other modes use the server-held signer as before.
func uploadAuthFor(mode encryption.EncryptionMode, serverAuth, serviceAuth blossom.AuthSigner, att AttachmentInput, blob []byte) (blossom.AuthSigner, bool) {
	switch mode {
	case encryption.ModeServerSide:
		return serverAuth, true
	case encryption.ModeClientSide:
	default:
		// Unencrypted mode: the blob is sealed by the server and stored under
		// Mail's service key (the user's session is not needed or held).
		return serviceAuth, serviceAuth != nil
	}
	if att.UploadAuth == nil {
		return nil, false
	}
	return blossom.NewPresignedUploadAuth(att.UploadAuth, blossom.BlobHash(blob)), true
}

// toTransportAttachments maps send-request attachments to transport MIME
// attachments delivered to recipients. The bytes are the caller-provided
// content (plaintext for server/none mode). Note: attachment MIME parts are
// not yet per-recipient encrypted — that mirrors the body's current
// first-recipient simplification and is a follow-up.
func toTransportAttachments(atts []AttachmentInput) []transport.Attachment {
	if len(atts) == 0 {
		return nil
	}
	out := make([]transport.Attachment, len(atts))
	for i, a := range atts {
		out[i] = transport.Attachment{Filename: a.Filename, ContentType: a.ContentType, Data: a.Data}
	}
	return out
}

// attachmentBlob returns the bytes to upload for an attachment given the
// email's encryption mode, and the wrapped key when the server sealed them.
// Client mode uploads the client's envelope as-is; server mode NIP-44
// self-encrypts the base64-encoded bytes; unencrypted mode is sealed under the
// attachment KEK, and refused (ErrAttachmentNotSealable) without a sealer so a
// readable file never reaches Blossom.
func (s *Service) attachmentBlob(ctx context.Context, senderNpub string, mode encryption.EncryptionMode, att AttachmentInput, rowID string) ([]byte, string, error) {
	switch mode {
	case encryption.ModeClientSide:
		// Already ciphertext from the client; Send refuses anything else, and
		// this re-check keeps a plaintext file off Blossom if a future caller
		// skips Send.
		if !encryption.IsEncryptedAttachment(att.Data) {
			return nil, "", fmt.Errorf("%w: %w", ErrClientAttachmentNotEncrypted, logsafe.Foreign(att.Filename))
		}
		return att.Data, "", nil
	case encryption.ModeServerSide:
		res, err := s.encryptionSvc.EncryptForRecipient(ctx, &encryption.EncryptionRequest{
			Plaintext:       base64.StdEncoding.EncodeToString(att.Data),
			SenderPubkey:    senderNpub,
			RecipientPubkey: senderNpub, // self-encrypt the sender's stored copy
			Mode:            encryption.ModeServerSide,
		})
		if err != nil {
			return nil, "", err
		}
		return []byte(res.Ciphertext), "", nil
	default:
		if s.sealer == nil {
			return nil, "", ErrAttachmentNotSealable
		}
		return s.sealer.Seal(att.Data, rowID)
	}
}

// storedMode resolves the encryption mode an email's body was persisted under.
// Pre-migration rows have a nil EncryptionMode; fall back to the IsEncrypted
// flag, treating unknown-but-encrypted bodies as client-decryptable rather than
// risking a server-side decrypt of bytes that may not be ciphertext.
func storedMode(email *storage.Email) encryption.EncryptionMode {
	if email.EncryptionMode != nil && *email.EncryptionMode != "" {
		return encryption.EncryptionMode(*email.EncryptionMode)
	}
	if email.IsEncrypted {
		return encryption.ModeClientSide
	}
	return encryption.ModeNone
}

// bodyAtRest returns the body to persist for the sender's stored ("sent")
// copy and the encryption mode recorded alongside it. Plaintext is never
// stored when encryption was requested: server-side bodies are self-encrypted
// (sender<->sender) so the sender can later read their own copy, and if that
// encryption fails the body is dropped rather than persisted in the clear.
func (s *Service) bodyAtRest(ctx context.Context, req *SendRequest) (string, string) {
	switch req.EncryptionMode {
	case encryption.ModeClientSide:
		// Already ciphertext from the client (NIP-07).
		return req.PreEncryptedBody, string(encryption.ModeClientSide)

	case encryption.ModeServerSide:
		if s.encryptionSvc == nil {
			s.logger.Warn("No encryption service available; dropping sent-copy body to avoid storing plaintext")
			return "", string(encryption.ModeServerSide)
		}
		res, err := s.encryptionSvc.EncryptForRecipient(ctx, &encryption.EncryptionRequest{
			Plaintext:       req.Body,
			SenderPubkey:    req.SenderNpub,
			RecipientPubkey: req.SenderNpub, // self-encrypt the sender's stored copy
			Mode:            encryption.ModeServerSide,
		})
		if err != nil {
			s.logger.Warn("Failed to encrypt sent-copy body at rest; dropping body", zap.Error(err))
			return "", string(encryption.ModeServerSide)
		}
		return res.Ciphertext, string(encryption.ModeServerSide)

	default:
		return req.Body, string(encryption.ModeNone)
	}
}

func stringPtr(s string) *string {
	return &s
}

// nonEmptyPtr stores a missing value as NULL rather than "": message_id is
// unique, and an empty string would collide with every other empty one.
func nonEmptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Server-side (NIP-46) mode encrypts ONE body to ONE recipient's key on the
// server. It used to send whatever that could not cover in plaintext (no key,
// attachments) or undecryptable (extra recipients) while the user believed the
// message was encrypted. These refuse the send instead.
var (
	ErrServerModeOneRecipient = errors.New("server-side encryption can send to exactly one recipient; remove the others or send without encryption")
	ErrServerRecipientNoKey   = errors.New("server-side encryption needs the recipient's Nostr key, and none was found; send without encryption instead")
	ErrServerModeAttachments  = errors.New("server-side encryption cannot encrypt attachments; remove them or send without encryption")
)

// checkServerModeSendable refuses a server-side send that its single encrypted
// body cannot fully cover. resolved maps recipient address to Nostr pubkey.
func checkServerModeSendable(req *SendRequest, resolved map[string]string) error {
	if len(req.To) != 1 || len(req.CC) != 0 || len(req.BCC) != 0 {
		return ErrServerModeOneRecipient
	}
	if len(req.Attachments) != 0 {
		return ErrServerModeAttachments
	}
	if resolved[req.To[0]] == "" {
		return fmt.Errorf("%w (%s)", ErrServerRecipientNoKey, req.To[0])
	}
	return nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
