package api

import (
	"encoding/base64"
	"encoding/json"
	stderrors "errors"
	"net/http"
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
	"go.uber.org/zap"
)

// EmailHandler handles email-related API endpoints
// This uses the full email service with transport, encryption, and identity
type EmailHandler struct {
	emailSvc *email.Service
	logger   *zap.Logger
}

// NewEmailHandler creates a new email handler
func NewEmailHandler(emailSvc *email.Service, logger *zap.Logger) *EmailHandler {
	return &EmailHandler{
		emailSvc: emailSvc,
		logger:   logger,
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

	// Send the email
	result, err := h.emailSvc.Send(r.Context(), sendReq)
	if err != nil {
		h.logger.Error("Failed to send email", zap.Error(err))
		// Sender-eligibility failures are CLIENT errors (the user needs to
		// register/verify their @cloistr.xyz address or is sending from an
		// address they don't own) — return 4xx, not 500.
		var rateLimited *email.RateLimitError
		switch {
		case stderrors.Is(err, identity.ErrNoUnifiedAddress),
			stderrors.Is(err, identity.ErrAddressNotVerified):
			errors.Forbidden("SENDER_ADDRESS_REQUIRED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, identity.ErrFromAddressMismatch),
			stderrors.Is(err, identity.ErrAddressOwnershipMismatch):
			errors.Forbidden("SENDER_ADDRESS_MISMATCH", err.Error()).WriteResponse(w)
		// Anonymous identities are receive-only — a permanent 403, not a retry.
		case stderrors.Is(err, email.ErrSendNotPermitted):
			errors.Forbidden("SEND_NOT_PERMITTED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrSendSuspended):
			errors.Forbidden("SEND_SUSPENDED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrClientAttachmentNotEncrypted):
			errors.BadRequest("ATTACHMENT_NOT_ENCRYPTED", err.Error()).WriteResponse(w)
		case stderrors.Is(err, email.ErrClientBodyNotEncrypted):
			errors.BadRequest("BODY_NOT_ENCRYPTED", err.Error()).WriteResponse(w)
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
		Status:         "sent",
		MessageID:      result.MessageID,
		EncryptionMode: req.EncryptionMode,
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
			Error:     r.Error,
		})
	}

	h.logger.Info("Email sent via v2 endpoint",
		zap.Bool("success", result.Success),
		zap.String("message_id", result.MessageID),
		zap.Int("recipients", len(req.To)))

	h.respondJSON(w, http.StatusOK, resp)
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
	fetch := h.emailSvc.GetEmail
	if r.URL.Query().Get("peek") == "1" {
		fetch = h.emailSvc.PeekEmail
	}
	result, err := fetch(r.Context(), userNpub, emailID)
	if err != nil {
		h.logger.Warn("Failed to get email", zap.Error(err), zap.String("email_id", emailID))
		errors.NotFound("RESOURCE_NOT_FOUND", "email not found").WriteResponse(w)
		return
	}

	// Build attachment list (metadata only — content via separate endpoint)
	attachments := attachmentList(result.Attachments)

	resp := GetEmailResponseV2{
		ID:                       result.ID,
		From:                     result.From,
		To:                       []string{result.To},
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
		Labels:                   result.Labels,
		Attachments:              attachments,
		CreatedAt:                result.CreatedAt.Format("2006-01-02T15:04:05Z"),
		NostrVerified:            result.NostrVerified,
		ThreadID:                 result.ThreadID,
		SenderCheck:              result.SenderCheck,
	}
	if result.CC != "" {
		resp.CC = []string{result.CC}
	}

	if result.ReadAt != nil {
		resp.ReadAt = result.ReadAt.Format("2006-01-02T15:04:05Z")
	}
	if result.NostrVerifiedAt != nil {
		resp.NostrVerifiedAt = result.NostrVerifiedAt.Format("2006-01-02T15:04:05Z")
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

// ListEmailsV2 lists emails for the authenticated user, or threads when
// group=thread is set.
func (h *EmailHandler) ListEmailsV2(w http.ResponseWriter, r *http.Request) {
	h.logger.Debug("ListEmailsV2: processing request")

	userNpub := getUserID(r.Context())
	if userNpub == "" {
		errors.Unauthorized("AUTH_REQUIRED", "not authenticated").WriteResponse(w)
		return
	}

	// Delegate to thread listing when group=thread is requested.
	if r.URL.Query().Get("group") == "thread" {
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

	// Filter — base fields
	filter := &storage.EmailFilter{
		Direction:   query.Get("direction"),
		Status:      query.Get("status"),
		Folder:      query.Get("folder"),
		Search:      query.Get("search"),
		FromAddress: query.Get("from"),
		ToAddress:   query.Get("to"),
		InReplyTo:   query.Get("in_reply_to"),
	}

	// Single-label filter: ?label=<value> matches emails that carry that label.
	if v := query.Get("label"); v != "" {
		filter.Labels = []string{v}
	}

	// Boolean filter params
	if v := query.Get("unread"); v == "true" {
		t := true
		filter.Unread = &t
	} else if v == "false" {
		f := false
		filter.Unread = &f
	}
	if v := query.Get("starred"); v == "true" {
		t := true
		filter.Starred = &t
	}
	if v := query.Get("has_attachment"); v == "true" {
		t := true
		filter.HasAttachment = &t
	}

	// Date-range params (RFC3339 or YYYY-MM-DD)
	if v := query.Get("before"); v != "" {
		if t, err := parseDate(v); err == nil {
			filter.Before = &t
		}
	}
	if v := query.Get("after"); v != "" {
		if t, err := parseDate(v); err == nil {
			filter.After = &t
		}
	}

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

	filter := &storage.EmailFilter{
		Folder: query.Get("folder"),
	}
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

	mailboxPubkey, err := h.emailSvc.ResolveMailboxPubkey(r.Context(), userNpub)
	if err != nil || mailboxPubkey == "" {
		errors.InternalError("INTERNAL_ERROR", "failed to resolve mailbox").WriteResponse(w)
		return
	}

	messages, err := h.emailSvc.DB().GetThreadMessages(r.Context(), mailboxPubkey, threadID)
	if err != nil {
		h.logger.Error("Failed to get thread messages", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to get thread").WriteResponse(w)
		return
	}

	if len(messages) == 0 {
		errors.NotFound("RESOURCE_NOT_FOUND", "thread not found").WriteResponse(w)
		return
	}

	// Mark received messages read unless peeking (R26).
	if !peek {
		if err := h.emailSvc.DB().MarkThreadRead(r.Context(), mailboxPubkey, threadID); err != nil {
			h.logger.Warn("Failed to mark thread read", zap.Error(err))
			// non-fatal
		}
	}

	// Compute new_participant: collect the set of addresses seen in earlier
	// messages' From/To/Cc, then mark a received message as new_participant
	// if its From address was not seen before.
	seenAddresses := map[string]struct{}{}
	addAddresses := func(msg *storage.Email, include bool) {
		if !include {
			return
		}
		seenAddresses[strings.ToLower(msg.FromAddress)] = struct{}{}
		seenAddresses[strings.ToLower(msg.ToAddress)] = struct{}{}
		if msg.CC != nil {
			for _, a := range strings.Split(*msg.CC, ",") {
				seenAddresses[strings.ToLower(strings.TrimSpace(a))] = struct{}{}
			}
		}
	}

	resp := GetThreadResponse{ThreadID: threadID}
	for i, msg := range messages {
		// Before processing this message, record whether it's a new participant.
		fromLower := strings.ToLower(msg.FromAddress)
		isNew := false
		if msg.Direction == "received" {
			_, known := seenAddresses[fromLower]
			isNew = !known
		}
		// Add all addresses from this message to the seen set for subsequent messages.
		addAddresses(msg, i >= 0)

		// Build attachment list (metadata only).
		var attachments []AttachmentResponseV2
		for _, a := range msg.Labels { // labels not attachments; attachments fetched separately
			_ = a
		}
		_ = attachments

		msgResp := ThreadMessageResponse{
			ID:             msg.ID,
			From:           msg.FromAddress,
			To:             []string{msg.ToAddress},
			Subject:        msg.Subject,
			IsEncrypted:    msg.IsEncrypted,
			ThreadID:       threadID,
			NewParticipant: isNew,
			Folder:         msg.Folder,
			Labels:         msg.Labels,
			NostrVerified:  msg.NostrVerified,
			CreatedAt:      msg.CreatedAt.Format("2006-01-02T15:04:05Z"),
		}
		if msg.CC != nil {
			msgResp.CC = []string{*msg.CC}
		}
		if msg.MessageID != nil {
			msgResp.MessageID = *msg.MessageID
		}
		if msg.InReplyTo != nil {
			msgResp.InReplyTo = *msg.InReplyTo
		}
		if msg.References != nil {
			msgResp.References = *msg.References
		}
		if msg.SenderCheck != nil {
			msgResp.SenderCheck = *msg.SenderCheck
		}
		if msg.ReadAt != nil {
			msgResp.ReadAt = msg.ReadAt.Format("2006-01-02T15:04:05Z")
		}
		if msg.NostrVerifiedAt != nil {
			msgResp.NostrVerifiedAt = msg.NostrVerifiedAt.Format("2006-01-02T15:04:05Z")
		}
		if msg.SenderNpub != nil {
			msgResp.SenderPubkey = *msg.SenderNpub
		}
		if msg.EncryptionMode != nil {
			msgResp.EncryptionMode = *msg.EncryptionMode
		}
		// Body: same logic as GetEmailV2 — if encrypted and no decrypted body
		// available, set RequiresClientDecryption.
		if msg.IsEncrypted && msg.EncryptionMode != nil && *msg.EncryptionMode == "client" {
			msgResp.RequiresClientDecryption = true
			msgResp.EncryptedBody = msg.Body
		} else {
			msgResp.Body = msg.Body
			if msg.HTMLBody != nil {
				msgResp.HTMLBody = *msg.HTMLBody
			}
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

// DeleteThreadV2 handles DELETE /email/thread/{thread_id}.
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

	if err := h.emailSvc.DB().DeleteThread(r.Context(), mailboxPubkey, threadID); err != nil {
		h.logger.Error("Failed to delete thread", zap.Error(err))
		errors.InternalError("INTERNAL_ERROR", "failed to delete thread").WriteResponse(w)
		return
	}

	h.respondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
