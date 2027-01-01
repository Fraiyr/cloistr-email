package email

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/blossom"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/metrics"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/storage"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Delivery of a received message into mailboxes. The rule throughout: once we
// answer "accepted" the sender drops its copy, so anything not stored must be
// answered as an error or be visible to the recipient.

// errNoSuchRecipient means the address stopped existing after RCPT accepted it.
var errNoSuchRecipient = errors.New("no such recipient")

// neverStorable reports whether retrying err is pointless: the database refuses
// this message's data, or there is nobody to deliver it to.
func neverStorable(err error) bool {
	return errors.Is(err, errNoSuchRecipient) || storage.IsRefusedData(err)
}

// deliver stores the message for each recipient. It returns nil only when every
// recipient has it. A temporary error makes the sender retry; those who already
// have their copy do not get another (see storeForRecipient). When no retry can
// help, the error is permanent, so the sender gets a bounce at once instead of
// days of retries.
func (p *InboundProcessor) deliver(ctx context.Context, parsed *ParsedMessage, to []string, verifyResult *VerificationResult) error {
	var failed []error
	retry := false
	for _, recipient := range to {
		err := p.storeForRecipient(ctx, parsed, recipient, verifyResult)
		if err == nil {
			continue
		}
		reason := metrics.NotStoredTemporary
		if neverStorable(err) {
			reason = metrics.NotStoredPermanent
		} else {
			retry = true
		}
		metrics.InboundNotStoredTotal.WithLabelValues(reason).Inc()
		p.logger.Error("Failed to store message for recipient",
			zap.String("recipient_domain", logsafe.Domain(recipient)), zap.String("reason", reason), zap.Error(err))
		failed = append(failed, err)
	}
	if len(failed) == 0 {
		return nil
	}
	err := fmt.Errorf("not stored for %d of %d recipients: %w", len(failed), len(to), errors.Join(failed...))
	if retry {
		return err
	}
	return transport.NewPermanentError(err)
}

// maxMessageIDLen is RFC 5322's line limit. A longer ID is no use as one, and
// would not fit the database's index.
const maxMessageIDLen = storage.MaxMessageIDLen

// usableMessageID returns the message's own ID, or "" when it has none worth
// the name: missing, blank, "<>", or with unprintable characters. Senders that
// write such a thing write the same one every time, so it identifies nothing.
func usableMessageID(raw string) string {
	id := strings.TrimSpace(raw)
	if strings.Trim(id, "<> \t") == "" || len(id) > maxMessageIDLen {
		return ""
	}
	for _, r := range id {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return ""
		}
	}
	return id
}

// contentMessageID is an ID made from the message itself: the same bytes, as in
// a sender's retry, always give the same ID.
func contentMessageID(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "<" + hex.EncodeToString(sum[:20]) + "@no-message-id.invalid>"
}

// chooseMessageID decides under which ID to store email, or reports that the
// mailbox already has this message.
//
// The sender picks the Message-ID, so a repeated one proves nothing by itself:
// only the same sender and content make it the same message. Otherwise anyone
// could make another person's mail vanish by sending its ID first.
func (p *InboundProcessor) chooseMessageID(ctx context.Context, email *storage.Email, parsed *ParsedMessage) (id string, delivered bool, err error) {
	candidates := []string{contentMessageID(parsed.RawMessage)}
	if own := usableMessageID(parsed.MessageID); own != "" {
		candidates = []string{own, candidates[0]}
	}
	for _, c := range candidates {
		existing, err := p.db.FindReceivedByMessageID(ctx, email.MailboxPubkey, c)
		if err != nil {
			return "", false, err
		}
		if existing == nil {
			return c, false, nil
		}
		atts, err := p.db.GetAttachmentsByEmail(ctx, existing.ID)
		if err != nil {
			return "", false, err
		}
		if sameMessage(existing, atts, email, parsed.Attachments) {
			return "", true, nil
		}
		p.logger.Warn("Message-ID reused by a different message; keeping both", zap.String("existing_id", existing.ID))
	}
	return "<" + uuid.NewString() + "@no-message-id.invalid>", false, nil
}

func htmlOf(e *storage.Email) string {
	if e.HTMLBody == nil {
		return ""
	}
	return *e.HTMLBody
}

func sameMessage(a *storage.Email, aAtts []*storage.Attachment, b *storage.Email, bAtts []ParsedAttachment) bool {
	if !strings.EqualFold(a.FromAddress, b.FromAddress) || a.Subject != b.Subject ||
		a.Body != b.Body || htmlOf(a) != htmlOf(b) {
		return false
	}
	key := func(name string, size int64) string { return fmt.Sprintf("%d %s", size, name) }
	var ak, bk []string
	for _, x := range aAtts {
		var size int64
		if x.SizeBytes != nil {
			size = *x.SizeBytes
		}
		ak = append(ak, key(x.Filename, size))
	}
	for _, x := range bAtts {
		bk = append(bk, key(storableText(x.Filename), int64(len(x.Data))))
	}
	slices.Sort(ak)
	slices.Sort(bk)
	return slices.Equal(ak, bk)
}

// attachmentNeverSaveable reports whether no retry can save an attachment: this
// deployment stores none, or the file server refuses this file itself.
func (p *InboundProcessor) attachmentNeverSaveable(err error) bool {
	var status *blossom.StatusError
	return errors.As(err, &status) &&
		(status.Code == http.StatusRequestEntityTooLarge || status.Code == http.StatusUnsupportedMediaType)
}

// uploadAttachments saves the content of each attachment and returns the rows
// to record. A failure is an error, so the sender retries, unless no retry can
// help: then the row is kept without content, which the recipient sees as a
// missing attachment, by name.
//
// Filenames are user content: logs name the row id and size instead.
func (p *InboundProcessor) uploadAttachments(ctx context.Context, atts []ParsedAttachment) ([]*storage.Attachment, error) {
	records := make([]*storage.Attachment, 0, len(atts))
	for _, att := range atts {
		size := int64(len(att.Data))
		contentType := storableText(att.ContentType)
		record := &storage.Attachment{
			// The id is fixed before upload: the sealed key is bound to it.
			ID:          uuid.New().String(),
			Filename:    storableText(att.Filename),
			ContentType: &contentType,
			SizeBytes:   &size,
		}
		records = append(records, record)
		fields := []zap.Field{zap.String("attachment_id", record.ID), zap.Int64("size_bytes", size)}

		if p.uploader == nil {
			metrics.InboundAttachmentsMissingTotal.Inc()
			p.logger.Warn("No attachment uploader configured; the message will show this attachment as missing", fields...)
			continue
		}
		blob, err := p.uploader.UploadFor(ctx, record.ID, att.Data)
		if err != nil {
			if !p.attachmentNeverSaveable(err) {
				return nil, fmt.Errorf("save attachment %s: %w", record.ID, err)
			}
			metrics.InboundAttachmentsMissingTotal.Inc()
			p.logger.Error("Attachment can never be saved; the message will show it as missing", append(fields, zap.Error(err))...)
			continue
		}
		record.BlossomSHA256 = &blob.SHA256
		record.BlobKey = &blob.Key
		if blob.URL != "" {
			record.BlossomURL = &blob.URL
		}
	}
	return records, nil
}

// storeWithAttachments stores the message and its attachment rows, or neither:
// a message left without some of its rows would look complete, and a retry
// would not repair it.
func (p *InboundProcessor) storeWithAttachments(ctx context.Context, email *storage.Email, atts []*storage.Attachment) error {
	if err := p.db.CreateEmail(ctx, email); err != nil {
		return fmt.Errorf("failed to store email: %w", err)
	}
	for _, a := range atts {
		a.EmailID = email.ID
		if err := p.db.CreateAttachment(ctx, a); err != nil {
			err = fmt.Errorf("failed to record attachment %s: %w", a.ID, err)
			// The request may have run out of time; the cleanup still has to run.
			undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if undoErr := p.db.DiscardEmail(undo, email.ID); undoErr != nil {
				err = errors.Join(err, undoErr)
			}
			return err
		}
	}
	return nil
}
