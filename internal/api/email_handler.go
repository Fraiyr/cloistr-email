package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-common/errors"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/email"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/identity"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// EmailHandler handles email-related API endpoints
// This uses the full email service with transport, encryption, and identity
type EmailHandler struct {
	emailSvc *email.Service
	logger   *zap.Logger

	// sends is nil in tests that do not need it.
	sends SendLedger

	// sendTime bounds one send.
	sendTime time.Duration
}

// NewEmailHandler creates a new email handler
func NewEmailHandler(emailSvc *email.Service, logger *zap.Logger) *EmailHandler {
	return &EmailHandler{
		emailSvc: emailSvc,
		logger:   logger,
		sendTime: sendTime,
	}
}

func (h *EmailHandler) respondJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if data != nil {
		_ = json.NewEncoder(w).Encode(data)
	}
}

// SendEmailV2 sends an email with full encryption and transport support
func (h *EmailHandler) SendEmailV2(w http.ResponseWriter, r *http.Request) {
	h.logger.Debug("SendEmailV2: processing request")

	// Get user's npub from context (set by auth middleware)
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	var req SendEmailRequestV2
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.BadRequest("INVALID_INPUT", "invalid request body").WriteResponse(w)
		return
	}

	// Header-bound fields must not carry line breaks: one would let the sender
	// write their own headers (a second, DKIM-signed From; Reply-To) or
	// replace the body.
	if field := headerBreakField(&req); field != "" {
		errors.BadRequest("HEADER_INJECTION", field+" must not contain line breaks").WriteResponse(w)
		return
	}

	// Validate required fields
	if len(req.To) == 0 {
		errors.BadRequest("VALIDATION_FAILED", "at least one recipient is required").WriteResponse(w)
		return
	}
	if req.Subject == "" {
		errors.BadRequest("VALIDATION_FAILED", "subject is required").WriteResponse(w)
		return
	}

	// Determine encryption mode
	var encMode encryption.EncryptionMode
	switch req.EncryptionMode {
	case EncryptionModeServer:
		encMode = encryption.ModeServerSide
		if req.Body == "" {
			errors.BadRequest("VALIDATION_FAILED", "body is required for server-side encryption").WriteResponse(w)
			return
		}
	case EncryptionModeClient:
		encMode = encryption.ModeClientSide
		if req.PreEncryptedBody == "" {
			errors.BadRequest("VALIDATION_FAILED", "pre_encrypted_body is required for client-side encryption").WriteResponse(w)
			return
		}
	case EncryptionModeNone, "":
		encMode = encryption.ModeNone
		if req.Body == "" {
			errors.BadRequest("VALIDATION_FAILED", "body is required").WriteResponse(w)
			return
		}
	default:
		errors.BadRequest("INVALID_INPUT", "invalid encryption_mode: must be 'none', 'server', or 'client'").WriteResponse(w)
		return
	}

	// Decode any attachments (base64 -> bytes).
	var attachments []email.AttachmentInput
	for _, a := range req.Attachments {
		data, err := base64.StdEncoding.DecodeString(a.DataBase64)
		if err != nil {
			errors.BadRequest("INVALID_INPUT", "attachment data_base64 is not valid base64: "+a.Filename).WriteResponse(w)
			return
		}
		attachments = append(attachments, email.AttachmentInput{
			Filename:    a.Filename,
			ContentType: a.ContentType,
			Data:        data,
			UploadAuth:  a.UploadAuth,
		})
	}

	// Build send request
	sendReq := &email.SendRequest{
		SenderNpub:       userNpub,
		From:             req.From,
		To:               req.To,
		CC:               req.CC,
		BCC:              req.BCC,
		Subject:          req.Subject,
		Body:             req.Body,
		HTMLBody:         req.HTMLBody,
		EncryptionMode:   encMode,
		PreEncryptedBody: req.PreEncryptedBody,
		RecipientPubkeys: req.RecipientPubkeys,
		InReplyTo:        req.InReplyTo,
		References:       req.References,
		Attachments:      attachments,
	}

	// Once begun, a send is finished even when the page goes away or nginx
	// gives up: the message may be out already.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), h.sendTime)
	defer cancel()
	if req.SendID != "" && h.sends != nil {
		if !isValidUUID(req.SendID) {
			errors.BadRequest("VALIDATION_FAILED", "send_id must be a UUID").WriteResponse(w)
			return
		}
		claimed, err := h.sends.Claim(ctx, userNpub, req.SendID)
		if err != nil {
			h.logger.Error("Not sending: cannot tell whether this message went out before", zap.Error(err))
			errors.New("SEND_UNAVAILABLE", "Your message was not sent. Please try again in a moment.", http.StatusServiceUnavailable).WriteResponse(w)
			return
		}
		if !claimed {
			h.answerRepeat(w, r, userNpub, req.SendID)
			return
		}
	}
	release := func() {
		if req.SendID == "" || h.sends == nil {
			return
		}
		ctx, cancel := ledgerContext(ctx)
		defer cancel()
		if err := h.sends.Release(ctx, userNpub, req.SendID); err != nil {
			h.logger.Warn("Failed to release a send id", zap.Error(err))
		}
	}

	// Send the email
	result, err := h.emailSvc.Send(ctx, sendReq)
	if err != nil {
		release()
		h.logger.Error("Failed to send email", zap.Error(err))
		// Sender-eligibility failures are CLIENT errors (the user needs to
		// register/verify their @cloistr.xyz address or is sending from an
		// address they don't own) — return 4xx, not 500.
		var rateLimited *email.RateLimitError
		var undelivered *transport.DeliveryError
		switch {
		case stderrors.Is(err, identity.ErrNoUnifiedAddress),
			stderrors.Is(err, identity.ErrAddressNotVerified):
			errors.Forbidden("SENDER_ADDRESS_REQUIRED", "You need a Cloistr address before you can send mail. You choose it in Me.").WriteResponse(w)
		case stderrors.Is(err, identity.ErrFromAddressMismatch),
			stderrors.Is(err, identity.ErrAddressOwnershipMismatch):
			errors.Forbidden("SENDER_ADDRESS_MISMATCH", err.Error()).WriteResponse(w)
		// Anonymous identities are receive-only — a permanent 403, not a retry.
		case stderrors.Is(err, email.ErrSendNotPermitted):
			errors.Forbidden("SEND_NOT_PERMITTED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrSendSuspended):
			errors.Forbidden("SEND_SUSPENDED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrClientAttachmentNotEncrypted):
			errors.BadRequest("ATTACHMENT_NOT_ENCRYPTED", notEncryptedText).WriteResponse(w)
		case stderrors.Is(err, email.ErrClientBodyNotEncrypted):
			errors.BadRequest("BODY_NOT_ENCRYPTED", notEncryptedText).WriteResponse(w)
		case stderrors.Is(err, email.ErrClientBCCUnsupported):
			errors.BadRequest("CLIENT_MODE_BCC_UNSUPPORTED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrClientRecipientKeyMismatch):
			errors.BadRequest("RECIPIENT_KEY_MISMATCH", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrClientRecipientNotEncrypted):
			errors.BadRequest("RECIPIENT_NOT_ENCRYPTED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrServerModeOneRecipient):
			errors.BadRequest("SERVER_ENCRYPTION_ONE_RECIPIENT", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrServerModeAttachments):
			errors.BadRequest("SERVER_ENCRYPTION_NO_ATTACHMENTS", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrServerRecipientNoKey):
			errors.BadRequest("RECIPIENT_NOT_ENCRYPTED", err.Error()).WriteResponse(w)
		// Encrypting failed (for example the signer connection is down) and
		// nothing was sent: say so, never a generic 500 the user may retry
		// believing it went out.
		case stderrors.Is(err, transport.ErrServerEncryption):
			errors.New("SERVER_ENCRYPTION_FAILED", "encryption failed, so the message was NOT sent; reconnect your signer or send without encryption", http.StatusUnprocessableEntity).WriteResponse(w)
		case stderrors.As(err, &undelivered):
			errors.New("DELIVERY_FAILED", undeliveredText(undelivered), http.StatusUnprocessableEntity).WriteResponse(w)
		case stderrors.Is(err, email.ErrInvalidUploadAuth):
			errors.BadRequest("INVALID_UPLOAD_AUTH", err.Error()).WriteResponse(w)
		// Rate limits are transient: 429 + Retry-After so clients back off
		// instead of hammering.
		case stderrors.As(err, &rateLimited):
			retry := int(rateLimited.RetryAfter.Seconds())
			if retry < 1 {
				retry = 1
			}
			errors.TooManyRequests(string(rateLimited.Reason), rateLimited.Error(), retry).WriteResponse(w)
		default:
			errors.InternalError("INTERNAL_ERROR", err.Error()).WriteResponse(w)
		}
		return
	}

	// Build response
	resp := SendEmailResponseV2{
		Status:          "sent",
		MessageID:       result.MessageID,
		EncryptionMode:  req.EncryptionMode,
		FilesNotKept:    result.FilesNotKept,
		SentCopyMissing: result.SentCopyMissing,
	}

	if !result.Success {
		resp.Status = "failed"
		resp.Error = result.Error
	}

	for _, r := range result.Recipients {
		resp.RecipientResults = append(resp.RecipientResults, RecipientSendResult{
			Email:     r.Email,
			Success:   r.Success,
			Encrypted: r.Encrypted,
			Unknown:   r.Unknown,
			Waiting:   r.Waiting,
			Error:     r.Error,
		})
	}

	h.logger.Info("Email sent via v2 endpoint",
		zap.Bool("success", result.Success),
		zap.String("message_id", result.MessageID),
		zap.Int("recipient_count", len(req.To)))

	if !result.Success {
		release()
	} else if req.SendID != "" && h.sends != nil {
		// If this fails the id stays pending, later unknown, and is still not
		// sent again.
		ctx, cancel := ledgerContext(ctx)
		defer cancel()
		if answer, err := json.Marshal(resp); err != nil {
			h.logger.Error("Failed to encode a send result", zap.Error(err))
		} else if err := h.sends.Finish(ctx, userNpub, req.SendID, answer); err != nil {
			h.logger.Error("Failed to record a send", zap.Error(err))
		}
	}
	h.respondJSON(w, http.StatusOK, resp)
}

// undeliveredText says in plain words that nobody got the message, and why.
func undeliveredText(e *transport.DeliveryError) string {
	var b strings.Builder
	b.WriteString("Your message was not sent.")
	anyLater := false
	for _, r := range e.Recipients {
		reason, later := transport.Reason(r.Err)
		anyLater = anyLater || later
		fmt.Fprintf(&b, " %s: %s.", r.Address, strings.TrimRight(reason, "."))
	}
	if anyLater {
		b.WriteString(" Try again in about 15 minutes.")
	}
	return b.String()
}

// sendTime bounds one send, attachments included.
const sendTime = 5 * time.Minute

// sendLost is when a send without an answer cannot be running any more: its
// server was stopped, and nobody will ever say what became of it.
const sendLost = sendTime + time.Minute

// ledgerContext is for recording how a send ended. The time of the send itself
// may be over by then, and the record matters most in that case.
func ledgerContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
}

// SendLedger remembers sent messages by the id the page gave them.
type SendLedger interface {
	Claim(ctx context.Context, mailbox, id string) (bool, error)
	State(ctx context.Context, mailbox, id string) (answer []byte, began time.Time, err error)
	Finish(ctx context.Context, mailbox, id string, answer []byte) error
	Release(ctx context.Context, mailbox, id string) error
}

// WithSendLedger makes a repeated send answer with the first result.
func (h *EmailHandler) WithSendLedger(l SendLedger) *EmailHandler {
	h.sends = l
	return h
}

// answerRepeat answers a send whose id is taken: with the first result, or that
// it is still under way.
func (h *EmailHandler) answerRepeat(w http.ResponseWriter, r *http.Request, userNpub, id string) {
	answer, _, err := h.sends.State(r.Context(), userNpub, id)
	if err != nil {
		h.logger.Error("Failed to read a send", zap.Error(err))
	}
	if answer == nil {
		errors.New("SEND_IN_PROGRESS", "This message is already being sent.", http.StatusConflict).WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, json.RawMessage(answer))
}

// SendStateV2 handles GET /api/v2/email/send/{id}: what became of a send whose
// answer did not arrive. "state" is "sent" (with the result), "pending",
// "unknown" (its server was stopped, nobody can say) or "none": it never
// arrived, or failed, and may be tried again.
func (h *EmailHandler) SendStateV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	id := mux.Vars(r)["id"]
	if !isValidUUID(id) || h.sends == nil {
		errors.NotFound("RESOURCE_NOT_FOUND", "not found").WriteResponse(w)
		return
	}
	answer, began, err := h.sends.State(r.Context(), userNpub, id)
	switch {
	case err != nil:
		h.logger.Error("Failed to read a send", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to look up the message").WriteResponse(w)
	case !began.IsZero() && time.Since(began) > sendLost:
		h.respondJSON(w, http.StatusOK, map[string]any{"state": "unknown"})
	case !began.IsZero():
		h.respondJSON(w, http.StatusOK, map[string]any{"state": "pending"})
	case answer == nil:
		h.respondJSON(w, http.StatusOK, map[string]any{"state": "none"})
	default:
		h.respondJSON(w, http.StatusOK, map[string]any{"state": "sent", "result": json.RawMessage(answer)})
	}
}

// GetEmailV2 retrieves an email with decryption handling
func (h *EmailHandler) GetEmailV2(w http.ResponseWriter, r *http.Request) {
	h.logger.Debug("GetEmailV2: processing request")

	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	vars := mux.Vars(r)
	emailID := vars["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id is required").WriteResponse(w)
		return
	}

	// ?peek=1 reads without marking read (the Inbox opening protected
	// subjects). Opening a message marks it read.
	if !isValidUUID(emailID) {
		errors.NotFound("RESOURCE_NOT_FOUND", "email not found").WriteResponse(w)
		return
	}

	fetch := h.emailSvc.GetEmail
	if r.URL.Query().Get("peek") == "1" {
		fetch = h.emailSvc.PeekEmail
	}
	result, err := fetch(r.Context(), userNpub, emailID)
	if err != nil && !stderrors.Is(err, email.ErrEmailNotFound) {
		// Not "not found": the page would take the message for deleted.
		h.logger.Error("Failed to get email", zap.Error(err), zap.String("email_id", emailID))
		errors.InternalError("INTERNAL_ERROR", "failed to get email").WriteResponse(w)
		return
	}
	if err != nil {
		errors.NotFound("RESOURCE_NOT_FOUND", "email not found").WriteResponse(w)
		return
	}

	// Build attachment list (metadata only — content via separate endpoint)
	attachments := attachmentList(result.Attachments)

	resp := GetEmailResponseV2{
		ID:                       result.ID,
		From:                     result.From,
		To:                       parseAddressArray(result.To),
		CC:                       parseAddressArray(result.CC),
		Subject:                  result.Subject,
		Body:                     result.Body,
		HTMLBody:                 result.HTMLBody,
		EncryptedBody:            result.EncryptedBody,
		IsEncrypted:              result.IsEncrypted,
		EncryptionMode:           result.EncryptionMode,
		RequiresClientDecryption: result.RequiresClientDecryption,
		SenderPubkey:             result.SenderPubkey,
		MessageID:                result.MessageID,
		InReplyTo:                result.InReplyTo,
		References:               result.References,
		Folder:                   result.Folder,
		Status:                   result.Status,
		Labels:                   result.Labels,
		Attachments:              attachments,
		CreatedAt:                result.CreatedAt.Format("2006-01-02T15:04:05Z"),
		NostrVerified:            result.NostrVerified,
		ThreadID:                 result.ThreadID,
		SenderCheck:              result.SenderCheck,
		Direction:                result.Direction,
		OwnAddresses:             h.emailSvc.OwnAddresses(r.Context(), userNpub),
		NotDelivered:             notDeliveredList(result.Waiting),
	}

	if result.ReadAt != nil {
		resp.ReadAt = result.ReadAt.Format("2006-01-02T15:04:05Z")
	}
	if result.NostrVerifiedAt != nil {
		resp.NostrVerifiedAt = result.NostrVerifiedAt.Format("2006-01-02T15:04:05Z")
	}
	if result.DeletedAt != nil {
		resp.DeletedAt = result.DeletedAt.Format("2006-01-02T15:04:05Z")
	}

	h.respondJSON(w, http.StatusOK, resp)
}

// helper for nullable string pointers in attachment metadata.
func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// parseAddressArray splits a stored address list into single addresses. Never
// nil, so the JSON is always an array.
func parseAddressArray(s string) []string {
	out := []string{}
	if addrs, err := mail.ParseAddressList(s); err == nil {
		for _, a := range addrs {
			if a.Name == "" {
				out = append(out, a.Address)
				continue
			}
			// Quoted, so a comma in a name cannot split it into two recipients.
			name := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(a.Name)
			out = append(out, fmt.Sprintf(`"%s" <%s>`, name, a.Address))
		}
		return out
	}
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// bareAddress is the lower-case address alone, for comparing people whose
// display name varies between messages.
func bareAddress(s string) string {
	if a, err := mail.ParseAddress(s); err == nil {
		s = a.Address
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// notEncryptedText answers a send marked as encrypted whose content is not. The
// user cannot act on the reason, only on their signer.
const notEncryptedText = "Your message was not encrypted properly, so it was not sent. Reconnect your signer or reload the page, then try again."

// attachmentList describes a message's attachments, without their content.
func attachmentList(atts []storage.Attachment) []AttachmentResponseV2 {
	var out []AttachmentResponseV2
	for _, a := range atts {
		out = append(out, AttachmentResponseV2{
			AttachmentID: a.ID,
			Filename:     a.Filename,
			ContentType:  derefString(a.ContentType),
			Missing:      derefString(a.BlossomSHA256) == "",
		})
	}
	return out
}

// listFilter reads the list filters from the query string. The message list and
// the conversation list share it, so both understand the same filters.
func listFilter(query url.Values) *storage.EmailFilter {
	filter := &storage.EmailFilter{
		Direction:   query.Get("direction"),
		Status:      query.Get("status"),
		Folder:      query.Get("folder"),
		Search:      query.Get("search"),
		FromAddress: query.Get("from"),
		ToAddress:   query.Get("to"),
		InReplyTo:   query.Get("in_reply_to"),
	}
	if v := query.Get("label"); v != "" {
		filter.Labels = []string{v}
	}
	yes, no := true, false
	switch query.Get("unread") {
	case "true":
		filter.Unread = &yes
	case "false":
		filter.Unread = &no
	}
	if query.Get("starred") == "true" {
		filter.Starred = &yes
	}
	if query.Get("has_attachment") == "true" {
		filter.HasAttachment = &yes
	}
	// RFC3339 or YYYY-MM-DD; anything else is ignored.
	if t, err := parseDate(query.Get("before")); err == nil {
		filter.Before = &t
	}
	if t, err := parseDate(query.Get("after")); err == nil {
		filter.After = &t
	}
	return filter
}

// ListEmailsV2 lists emails for the authenticated user, or threads when
// group=thread is set.
func (h *EmailHandler) ListEmailsV2(w http.ResponseWriter, r *http.Request) {
	h.logger.Debug("ListEmailsV2: processing request")

	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	// Delegate to thread listing when group=thread is requested, unless the
	// caller wants Trash (status=deleted) — Trash lists messages singly.
	if r.URL.Query().Get("group") == "thread" && r.URL.Query().Get("status") != "deleted" {
		h.ListThreadsV2(w, r)
		return
	}

	// Parse query parameters
	query := r.URL.Query()

	// Pagination
	page := 1
	limit := 50
	if p := query.Get("page"); p != "" {
		if parsed, err := strconv.Atoi(p); err == nil && parsed > 0 {
			page = parsed
		}
	}
	if l := query.Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 100 {
			limit = parsed
		}
	}

	filter := listFilter(query)

	emails, total, err := h.emailSvc.ListEmails(r.Context(), userNpub, filter, listOptions(page, limit))
	if err != nil {
		h.logger.Error("Failed to list emails", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to list emails").WriteResponse(w)
		return
	}

	// Build response
	emailResponses := make([]EmailResponse, 0, len(emails))
	for _, e := range emails {
		senderNpub := ""
		if e.SenderNpub != nil {
			senderNpub = *e.SenderNpub
		}
		messageID := ""
		if e.MessageID != nil {
			messageID = *e.MessageID
		}
		inReplyTo := ""
		if e.InReplyTo != nil {
			inReplyTo = *e.InReplyTo
		}
		cc := ""
		if e.CC != nil {
			cc = *e.CC
		}

		labels := e.Labels
		if labels == nil {
			labels = []string{}
		}

		// Determine starred from labels
		isStarred := false
		for _, l := range labels {
			if l == `\Starred` {
				isStarred = true
				break
			}
		}

		resp := EmailResponse{
			ID:             e.ID,
			MessageID:      messageID,
			InReplyTo:      inReplyTo,
			From:           e.FromAddress,
			To:             e.ToAddress,
			CC:             cc,
			Subject:        e.Subject,
			IsEncrypted:    e.IsEncrypted,
			SenderNpub:     senderNpub,
			NostrVerified:  e.NostrVerified,
			CreatedAt:      e.CreatedAt.Format("2006-01-02T15:04:05Z"),
			Folder:         e.Folder,
			Status:         e.Status,
			Labels:         labels,
			IsStarred:      isStarred,
			HasAttachments: e.HasAttachments,
		}
		if e.ReadAt != nil {
			resp.ReadAt = e.ReadAt.Format("2006-01-02T15:04:05Z")
		}
		if e.NostrVerifiedAt != nil {
			resp.NostrVerifiedAt = e.NostrVerifiedAt.Format("2006-01-02T15:04:05Z")
		}
		if e.DeletedAt != nil {
			resp.DeletedAt = e.DeletedAt.Format("2006-01-02T15:04:05Z")
		}
		emailResponses = append(emailResponses, resp)
	}

	h.respondJSON(w, http.StatusOK, ListEmailsResponse{
		Emails: emailResponses,
		Total:  total,
		Page:   page,
		Limit:  limit,
	})
}

// DeleteEmailV2 soft-deletes an email
func (h *EmailHandler) DeleteEmailV2(w http.ResponseWriter, r *http.Request) {
	h.logger.Debug("DeleteEmailV2: processing request")

	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	vars := mux.Vars(r)
	emailID := vars["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id is required").WriteResponse(w)
		return
	}

	if err := h.emailSvc.DeleteEmail(r.Context(), userNpub, emailID); err != nil {
		h.logger.Warn("Failed to delete email", zap.Error(err), zap.String("email_id", emailID))
		errors.InternalError("INTERNAL_ERROR", "failed to delete email").WriteResponse(w)
		return
	}

	h.respondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// GetAttachmentV2 fetches and decrypts a single attachment from Blossom.
func (h *EmailHandler) GetAttachmentV2(w http.ResponseWriter, r *http.Request) {
	h.logger.Debug("GetAttachmentV2: processing request")

	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	vars := mux.Vars(r)
	emailID := vars["id"]
	attachmentID := vars["attachmentId"]
	if emailID == "" || attachmentID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id and attachment id are required").WriteResponse(w)
		return
	}

	res, err := h.emailSvc.GetAttachment(r.Context(), userNpub, emailID, attachmentID)
	if err != nil {
		h.logger.Warn("Failed to get attachment", zap.Error(err),
			zap.String("email_id", emailID), zap.String("attachment_id", attachmentID))
		errors.NotFound("RESOURCE_NOT_FOUND", "attachment not found").WriteResponse(w)
		return
	}

	resp := AttachmentResponseV2{
		Filename:                 res.Filename,
		ContentType:              res.ContentType,
		RequiresClientDecryption: res.RequiresClientDecryption,
	}
	if res.RequiresClientDecryption {
		resp.Ciphertext = res.Ciphertext
	} else {
		resp.DataBase64 = base64.StdEncoding.EncodeToString(res.Data)
	}
	h.respondJSON(w, http.StatusOK, resp)
}

// ArchiveEmailV2 moves an email to the archive folder.
func (h *EmailHandler) ArchiveEmailV2(w http.ResponseWriter, r *http.Request) {
	h.logger.Debug("ArchiveEmailV2: processing request")

	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	vars := mux.Vars(r)
	emailID := vars["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id is required").WriteResponse(w)
		return
	}

	if err := h.emailSvc.ArchiveEmail(r.Context(), userNpub, emailID); err != nil {
		h.logger.Warn("Failed to archive email", zap.Error(err), zap.String("email_id", emailID))
		errors.InternalError("INTERNAL_ERROR", "failed to archive email").WriteResponse(w)
		return
	}

	h.respondJSON(w, http.StatusOK, map[string]string{"status": "archived"})
}

// MarkReadV2 marks an email as read.
func (h *EmailHandler) MarkReadV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	emailID := mux.Vars(r)["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id required").WriteResponse(w)
		return
	}
	if err := h.emailSvc.MarkEmailRead(r.Context(), userNpub, emailID); err != nil {
		errors.InternalError("INTERNAL_ERROR", "failed to mark as read").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]string{"status": "read"})
}

// EmailStatsV2 returns mailbox counts for the navigation badges.
func (h *EmailHandler) EmailStatsV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	unread, err := h.emailSvc.UnreadInboxCount(r.Context(), userNpub)
	if err != nil {
		h.logger.Error("Failed to count unread emails", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to get email stats").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]int{"inbox_unread": unread})
}

// MarkUnreadV2 marks an email as unread.
func (h *EmailHandler) MarkUnreadV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	emailID := mux.Vars(r)["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id required").WriteResponse(w)
		return
	}
	if err := h.emailSvc.MarkEmailUnread(r.Context(), userNpub, emailID); err != nil {
		errors.InternalError("INTERNAL_ERROR", "failed to mark as unread").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]string{"status": "unread"})
}

// ToggleStarV2 stars or unstars an email.
func (h *EmailHandler) ToggleStarV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	emailID := mux.Vars(r)["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id required").WriteResponse(w)
		return
	}

	var req struct {
		Starred bool `json:"starred"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.BadRequest("INVALID_INPUT", "invalid request body").WriteResponse(w)
		return
	}

	if err := h.emailSvc.ToggleStar(r.Context(), userNpub, emailID, req.Starred); err != nil {
		errors.InternalError("INTERNAL_ERROR", "failed to update star").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]bool{"starred": req.Starred})
}

// AddLabelV2 adds a label to an email.
func (h *EmailHandler) AddLabelV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	emailID := mux.Vars(r)["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id required").WriteResponse(w)
		return
	}

	var req struct {
		Label string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Label == "" {
		errors.BadRequest("INVALID_INPUT", "label is required").WriteResponse(w)
		return
	}

	if err := h.emailSvc.AddLabel(r.Context(), userNpub, emailID, req.Label); err != nil {
		errors.InternalError("INTERNAL_ERROR", "failed to add label").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// RemoveLabelV2 removes a label from an email.
func (h *EmailHandler) RemoveLabelV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	emailID := mux.Vars(r)["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id required").WriteResponse(w)
		return
	}

	var req struct {
		Label string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Label == "" {
		errors.BadRequest("INVALID_INPUT", "label is required").WriteResponse(w)
		return
	}

	if err := h.emailSvc.RemoveLabel(r.Context(), userNpub, emailID, req.Label); err != nil {
		errors.InternalError("INTERNAL_ERROR", "failed to remove label").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// MoveEmailV2 moves an email to a specific folder.
func (h *EmailHandler) MoveEmailV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	emailID := mux.Vars(r)["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id required").WriteResponse(w)
		return
	}

	var req struct {
		Folder string `json:"folder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Folder == "" {
		errors.BadRequest("INVALID_INPUT", "folder is required").WriteResponse(w)
		return
	}

	if err := h.emailSvc.MoveEmail(r.Context(), userNpub, emailID, req.Folder); err != nil {
		errors.InternalError("INTERNAL_ERROR", "failed to move email").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]string{"status": "ok", "folder": req.Folder})
}

// BulkActionV2 performs a bulk action on multiple emails.
func (h *EmailHandler) BulkActionV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	var req struct {
		IDs    []string `json:"ids"`
		Action string   `json:"action"`
		Folder string   `json:"folder,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errors.BadRequest("INVALID_INPUT", "invalid request body").WriteResponse(w)
		return
	}
	if len(req.IDs) == 0 {
		errors.BadRequest("VALIDATION_FAILED", "ids is required").WriteResponse(w)
		return
	}
	if req.Action == "" {
		errors.BadRequest("VALIDATION_FAILED", "action is required").WriteResponse(w)
		return
	}

	bulkReq := &email.BulkActionRequest{
		IDs:    req.IDs,
		Action: req.Action,
		Folder: req.Folder,
	}
	if err := h.emailSvc.BulkAction(r.Context(), userNpub, bulkReq); err != nil {
		h.logger.Warn("Bulk action failed", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", err.Error()).WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// RestoreEmailV2 handles POST /api/v2/email/{id}/restore.
// Moves a Trash message back to its original folder.
func (h *EmailHandler) RestoreEmailV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	emailID := mux.Vars(r)["id"]
	if emailID == "" {
		errors.BadRequest("VALIDATION_FAILED", "email id required").WriteResponse(w)
		return
	}
	if err := h.emailSvc.RestoreEmail(r.Context(), userNpub, emailID); err != nil {
		if stderrors.Is(err, email.ErrNotInTrash) {
			errors.NotFound("RESOURCE_NOT_FOUND", "email not found in Trash").WriteResponse(w)
			return
		}
		h.logger.Warn("restore email failed", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to restore email").WriteResponse(w)
		return
	}
	h.respondJSON(w, http.StatusOK, map[string]string{"status": "restored"})
}

// DeleteEmailForeverV2 handles DELETE /api/v2/email/{id}/forever.
// Permanently removes a message that is currently in Trash (409 otherwise).
func (h *EmailHandler) DeleteEmailForeverV2(w http.ResponseWriter, r *http.Request) {
	id := mux.Vars(r)["id"]
	if !isValidUUID(id) {
		errors.NotFound("RESOURCE_NOT_FOUND", "message not found").WriteResponse(w)
		return
	}
	h.deleteForever(w, r, id)
}

// EmptyTrashV2 handles DELETE /api/v2/email/trash. One call removes a limited
// number of messages; "remaining" says how many are left to ask for.
func (h *EmailHandler) EmptyTrashV2(w http.ResponseWriter, r *http.Request) {
	h.deleteForever(w, r, "")
}

// deleteForever serves both. The optional body {"delete_auths": [...]} carries
// the user's signed permission for each stored file only they can delete; a
// request that lacks one is answered 409 with those files' hashes. To go on
// emptying Trash, "before" and the "kept" ids (as "skip") are sent back.
func (h *EmailHandler) deleteForever(w http.ResponseWriter, r *http.Request, id string) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}
	var body struct {
		DeleteAuths []*nostr.Event `json:"delete_auths"`
		Before      time.Time      `json:"before"`
		Skip        []string       `json:"skip"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil && !stderrors.Is(err, io.EOF) {
		errors.BadRequest("VALIDATION_FAILED", "invalid request body").WriteResponse(w)
		return
	}
	res, err := h.emailSvc.DeleteForever(r.Context(), userNpub, email.PurgeRequest{
		EmailID: id, Before: body.Before, Skip: body.Skip, Auths: body.DeleteAuths,
	})
	switch {
	case stderrors.Is(err, email.ErrNotInTrash):
		errors.New("NOT_IN_TRASH", "This message is not in Trash.", http.StatusConflict).WriteResponse(w)
	case err != nil:
		h.logger.Error("Failed to delete from Trash", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to delete from Trash").WriteResponse(w)
	case len(res.NeedAuth) > 0:
		h.respondJSON(w, http.StatusConflict, map[string]any{
			"code":    "FILES_NEED_SIGNATURE",
			"message": "Your signer has to confirm deleting the stored files.",
			"hashes":  res.NeedAuth,
			"before":  res.Before,
		})
	default:
		h.respondJSON(w, http.StatusOK, map[string]any{
			"deleted": res.Deleted, "kept": append([]string{}, res.Kept...), "remaining": res.Remaining, "before": res.Before,
		})
	}
}

// parseDate parses RFC3339 or YYYY-MM-DD date strings.
func parseDate(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Parse("2006-01-02", s)
}

// headerBreakField names the first header-bound field of req that contains a
// CR or LF, or returns "" if none does.
func headerBreakField(req *SendEmailRequestV2) string {
	has := func(v string) bool { return strings.ContainsAny(v, "\r\n") }
	anyOf := func(vs []string) bool {
		for _, v := range vs {
			if has(v) {
				return true
			}
		}
		return false
	}
	switch {
	case has(req.From):
		return "from"
	case anyOf(req.To):
		return "to"
	case anyOf(req.CC):
		return "cc"
	case anyOf(req.BCC):
		return "bcc"
	case has(req.Subject):
		return "subject"
	case has(req.InReplyTo):
		return "in_reply_to"
	case anyOf(req.References):
		return "references"
	}
	for _, a := range req.Attachments {
		if has(a.Filename) || has(a.ContentType) {
			return "attachments"
		}
	}
	return ""
}

// listOptions is one page of a mail list, newest first. Without OrderDesc the
// store sorts oldest first, which put a busy mailbox's new mail on its last
// page.
func listOptions(page, limit int) storage.ListOptions {
	return storage.ListOptions{
		Limit:     limit,
		Offset:    (page - 1) * limit,
		OrderBy:   "created_at",
		OrderDesc: true,
	}
}

// ============================================================================
// Thread handlers (migration 015)
// ============================================================================

// isValidUUID returns true if s is a standard UUID (any variant/version).
// A thread_id that is not a valid UUID is a 404 before any DB access.
func isValidUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

// ListThreadsV2 handles GET /email?group=thread.
// Returns one ThreadSummaryResponse per conversation.
func (h *EmailHandler) ListThreadsV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	query := r.URL.Query()
	page := 1
	limit := 25
	if p := query.Get("page"); p != "" {
		if parsed, err := strconv.Atoi(p); err == nil && parsed > 0 {
			page = parsed
		}
	}
	if l := query.Get("limit"); l != "" {
		if parsed, err := strconv.Atoi(l); err == nil && parsed > 0 && parsed <= 100 {
			limit = parsed
		}
	}

	filter := listFilter(query)
	if filter.Folder == "" {
		filter.Folder = "INBOX"
	}

	opts := storage.ListOptions{
		Limit:     limit,
		Offset:    (page - 1) * limit,
		OrderDesc: true,
	}

	// Get mailbox pubkey from npub.
	mailboxPubkey, err := h.emailSvc.ResolveMailboxPubkey(r.Context(), userNpub)
	if err != nil || mailboxPubkey == "" {
		errors.InternalError("INTERNAL_ERROR", "failed to resolve mailbox").WriteResponse(w)
		return
	}

	summaries, total, err := h.emailSvc.DB().ListThreads(r.Context(), mailboxPubkey, filter, opts)
	if err != nil {
		h.logger.Error("Failed to list threads", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to list threads").WriteResponse(w)
		return
	}

	resp := ListThreadsResponse{
		Threads: make([]ThreadSummaryResponse, 0, len(summaries)),
		Total:   total,
		Page:    page,
		Limit:   limit,
	}
	for _, s := range summaries {
		ts := ThreadSummaryResponse{
			ThreadID:       s.ThreadID,
			MessageCount:   s.MessageCount,
			UnreadCount:    s.UnreadCount,
			Participants:   s.Participants,
			ID:             s.ID,
			From:           s.FromAddress,
			To:             s.To,
			Subject:        s.Subject,
			Folder:         s.Folder,
			CreatedAt:      s.CreatedAt.Format("2006-01-02T15:04:05Z"),
			IsEncrypted:    s.IsEncrypted,
			Labels:         s.Labels,
			HasAttachments: s.HasAttachments,
			NostrVerified:  s.NostrVerified,
		}
		if s.ReadAt != nil {
			ts.ReadAt = s.ReadAt.Format("2006-01-02T15:04:05Z")
		}
		if s.SenderCheck != nil {
			ts.SenderCheck = *s.SenderCheck
		}
		if ts.Participants == nil {
			ts.Participants = []string{}
		}
		if ts.Labels == nil {
			ts.Labels = []string{}
		}
		resp.Threads = append(resp.Threads, ts)
	}

	h.respondJSON(w, http.StatusOK, resp)
}

// knownParticipants lists who belongs to a conversation: whoever opened it, whom
// they addressed, and everybody the user has written to in it. Anybody can send
// a message into a conversation, so writing to it makes nobody known, nor does
// being copied in by a newcomer.
func knownParticipants(messages []*email.GetEmailResult, own []string) map[string]bool {
	known := map[string]bool{}
	add := func(addrs ...string) {
		for _, a := range addrs {
			known[bareAddress(a)] = true
		}
	}
	add(own...)
	opened := false
	for _, m := range messages {
		if m.Direction == "draft" {
			continue
		}
		if !opened || m.Direction == "sent" {
			add(m.From)
			add(parseAddressArray(m.To)...)
			add(parseAddressArray(m.CC)...)
		}
		opened = true
	}
	return known
}

// GetThreadV2 handles GET /email/thread/{thread_id}.
// Returns all messages in the thread oldest first; marks received messages
// read unless ?peek=1.
func (h *EmailHandler) GetThreadV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	threadID := mux.Vars(r)["thread_id"]
	if !isValidUUID(threadID) {
		errors.NotFound("RESOURCE_NOT_FOUND", "thread not found").WriteResponse(w)
		return
	}

	peek := r.URL.Query().Get("peek") == "1"

	// GetThreadMessages handles mailbox resolution, mark-read, body-field
	// resolution (storedMode / htmlBodyFor / server-side decrypt), and
	// attachment loading. Using it here keeps GetThreadV2 and GetEmailV2
	// on the same code path so they cannot drift.
	messages, err := h.emailSvc.GetThreadMessages(r.Context(), userNpub, threadID, peek)
	if err != nil {
		h.logger.Error("Failed to get thread messages", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to get thread").WriteResponse(w)
		return
	}

	if len(messages) == 0 {
		errors.NotFound("RESOURCE_NOT_FOUND", "thread not found").WriteResponse(w)
		return
	}

	own := h.emailSvc.OwnAddresses(r.Context(), userNpub)
	known := knownParticipants(messages, own)
	resp := GetThreadResponse{ThreadID: threadID, OwnAddresses: own}
	for _, msg := range messages {
		isNew := msg.Direction == "received" && !known[bareAddress(msg.From)]

		msgResp := ThreadMessageResponse{
			ID:                       msg.ID,
			From:                     msg.From,
			To:                       parseAddressArray(msg.To),
			CC:                       parseAddressArray(msg.CC),
			Subject:                  msg.Subject,
			Body:                     msg.Body,
			HTMLBody:                 msg.HTMLBody,
			EncryptedBody:            msg.EncryptedBody,
			IsEncrypted:              msg.IsEncrypted,
			EncryptionMode:           string(msg.EncryptionMode),
			RequiresClientDecryption: msg.RequiresClientDecryption,
			SenderPubkey:             msg.SenderPubkey,
			MessageID:                msg.MessageID,
			InReplyTo:                msg.InReplyTo,
			References:               msg.References,
			ThreadID:                 threadID,
			SenderCheck:              msg.SenderCheck,
			NewParticipant:           isNew,
			Direction:                msg.Direction,
			Folder:                   msg.Folder,
			Labels:                   msg.Labels,
			Attachments:              attachmentList(msg.Attachments),
			NostrVerified:            msg.NostrVerified,
			CreatedAt:                msg.CreatedAt.Format("2006-01-02T15:04:05Z"),
			NotDelivered:             notDeliveredList(msg.Waiting),
		}
		if msg.ReadAt != nil {
			msgResp.ReadAt = msg.ReadAt.Format("2006-01-02T15:04:05Z")
		}
		if msg.NostrVerifiedAt != nil {
			msgResp.NostrVerifiedAt = msg.NostrVerifiedAt.Format("2006-01-02T15:04:05Z")
		}
		if msgResp.Labels == nil {
			msgResp.Labels = []string{}
		}
		resp.Messages = append(resp.Messages, msgResp)
	}

	h.respondJSON(w, http.StatusOK, resp)
}

// PatchThreadActionV2 handles PATCH /email/thread/{thread_id}/read,
// .../unread, and .../archive. The action is derived from the last path
// segment (registered as three separate literal routes, not a {action} var).
func (h *EmailHandler) PatchThreadActionV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	vars := mux.Vars(r)
	threadID := vars["thread_id"]

	// Derive action from the final path segment.
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	action := parts[len(parts)-1]

	if !isValidUUID(threadID) {
		errors.NotFound("RESOURCE_NOT_FOUND", "thread not found").WriteResponse(w)
		return
	}

	mailboxPubkey, err := h.emailSvc.ResolveMailboxPubkey(r.Context(), userNpub)
	if err != nil || mailboxPubkey == "" {
		errors.InternalError("INTERNAL_ERROR", "failed to resolve mailbox").WriteResponse(w)
		return
	}

	exists, err := h.emailSvc.DB().ThreadExists(r.Context(), mailboxPubkey, threadID)
	if err != nil {
		h.logger.Error("Failed to look up thread", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to look up thread").WriteResponse(w)
		return
	}
	if !exists {
		errors.NotFound("RESOURCE_NOT_FOUND", "thread not found").WriteResponse(w)
		return
	}

	switch action {
	case "read":
		err = h.emailSvc.DB().MarkThreadRead(r.Context(), mailboxPubkey, threadID)
	case "unread":
		err = h.emailSvc.DB().MarkThreadUnread(r.Context(), mailboxPubkey, threadID)
	case "archive":
		err = h.emailSvc.DB().ArchiveThread(r.Context(), mailboxPubkey, threadID)
	default:
		errors.BadRequest("VALIDATION_FAILED", "action must be read, unread, or archive").WriteResponse(w)
		return
	}

	if err != nil {
		h.logger.Error("Failed to apply thread action", zap.String("action", action), zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to apply action").WriteResponse(w)
		return
	}

	h.respondJSON(w, http.StatusOK, map[string]string{"status": action})
}

// DeleteThreadV2 handles DELETE /email/thread/{thread_id} with {"ids": [...]},
// the messages the user was shown. "remaining" counts those that are left.
func (h *EmailHandler) DeleteThreadV2(w http.ResponseWriter, r *http.Request) {
	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	threadID := mux.Vars(r)["thread_id"]
	if !isValidUUID(threadID) {
		errors.NotFound("RESOURCE_NOT_FOUND", "thread not found").WriteResponse(w)
		return
	}

	var body struct {
		IDs []string `json:"ids"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body)
	if err != nil || len(body.IDs) == 0 || slices.ContainsFunc(body.IDs, func(id string) bool { return !isValidUUID(id) }) {
		errors.BadRequest("VALIDATION_FAILED", "ids must name the messages to delete").WriteResponse(w)
		return
	}

	mailboxPubkey, err := h.emailSvc.ResolveMailboxPubkey(r.Context(), userNpub)
	if err != nil || mailboxPubkey == "" {
		errors.InternalError("INTERNAL_ERROR", "failed to resolve mailbox").WriteResponse(w)
		return
	}

	exists, err := h.emailSvc.DB().ThreadExists(r.Context(), mailboxPubkey, threadID)
	if err != nil {
		h.logger.Error("Failed to look up thread", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to look up thread").WriteResponse(w)
		return
	}
	if !exists {
		errors.NotFound("RESOURCE_NOT_FOUND", "thread not found").WriteResponse(w)
		return
	}

	left, err := h.emailSvc.DB().DeleteThread(r.Context(), mailboxPubkey, threadID, body.IDs)
	if err != nil {
		h.logger.Error("Failed to delete thread", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to delete thread").WriteResponse(w)
		return
	}

	h.respondJSON(w, http.StatusOK, map[string]any{"status": "deleted", "remaining": left})
}
