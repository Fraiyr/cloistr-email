package transport

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime/quotedprintable"
	"net"
	"net/smtp"
	"slices"
	"sort"
	"strings"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/metrics"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/signing"
	"go.uber.org/zap"
)

// SMTPConfig contains SMTP server configuration
type SMTPConfig struct {
	// Host is the SMTP server hostname
	Host string

	// Port is the SMTP server port (typically 587 for submission)
	Port int

	// Username for SMTP authentication
	Username string

	// Password for SMTP authentication
	Password string

	// UseTLS enables STARTTLS
	UseTLS bool

	// InsecureSkipVerify skips TLS certificate verification (for testing)
	InsecureSkipVerify bool

	// Timeout for SMTP operations
	Timeout time.Duration

	// LocalName is the hostname to use in HELO/EHLO (defaults to "localhost")
	LocalName string

	// DeliveryMode specifies how to deliver mail (relay, direct, or hybrid)
	DeliveryMode DeliveryMode

	// DKIM configuration for signing outbound mail (optional)
	DKIM *DKIMConfig

	// LocalDomains for hybrid mode - mail to these domains is delivered directly
	LocalDomains []string
}

// SMTPTransport implements Transport for SMTP delivery
type SMTPTransport struct {
	config     *SMTPConfig
	encryptor  *encryption.EmailEncryptor
	logger       *zap.Logger
	dkimSigner   *DKIMSigner   // legacy single-domain signer (from config.DKIM)
	dkimProvider DKIMProvider  // per-domain signer lookup (multi-domain / BYO)
	mxResolver   *MXResolver

	// Replaced in tests.
	resolveMX func(ctx context.Context, domain string) ([]string, error)
	tlsPolicy func(ctx context.Context, domain string) *stsPolicy
	toHost    func(ctx context.Context, addr string, rule hostRule, from string, to []string, message []byte) error
}

// DKIMProvider resolves the DKIM signer for a domain, or nil if none is
// configured for it. Backed by the served-domains table for multi-domain hosting.
type DKIMProvider interface {
	DKIMSignerFor(domain string) *DKIMSigner
}

// DKIMProviderFunc adapts a plain func to DKIMProvider.
type DKIMProviderFunc func(domain string) *DKIMSigner

// DKIMSignerFor implements DKIMProvider.
func (f DKIMProviderFunc) DKIMSignerFor(domain string) *DKIMSigner { return f(domain) }

// WithDKIMProvider sets a per-domain DKIM signer provider and returns the
// transport for chaining.
func (t *SMTPTransport) WithDKIMProvider(p DKIMProvider) *SMTPTransport {
	t.dkimProvider = p
	return t
}

// dkimSignerFor picks the DKIM signer for the From address' domain: the
// per-domain provider first, then the legacy single signer (used as-is when no
// provider is set, or only when its domain matches once a provider exists).
func (t *SMTPTransport) dkimSignerFor(fromAddress string) *DKIMSigner {
	domain := fromAddress
	if i := strings.LastIndex(fromAddress, "@"); i >= 0 {
		domain = strings.ToLower(fromAddress[i+1:])
	}
	if t.dkimProvider != nil {
		if s := t.dkimProvider.DKIMSignerFor(domain); s != nil {
			return s
		}
	}
	if t.dkimSigner != nil && (t.dkimProvider == nil || strings.EqualFold(t.dkimSigner.Domain(), domain)) {
		return t.dkimSigner
	}
	return nil
}

// NewSMTPTransport creates a new SMTP transport
func NewSMTPTransport(config *SMTPConfig, encryptor *encryption.EmailEncryptor, logger *zap.Logger) (*SMTPTransport, error) {
	if config.Timeout == 0 {
		config.Timeout = 30 * time.Second
	}
	if config.LocalName == "" {
		config.LocalName = "localhost"
	}
	if config.DeliveryMode == "" {
		config.DeliveryMode = DeliveryModeRelay
	}

	t := &SMTPTransport{
		config:     config,
		encryptor:  encryptor,
		logger:     logger,
		mxResolver: NewMXResolver(),
	}
	t.resolveMX = t.mxResolver.Resolve
	t.toHost = t.sendToHost
	t.tlsPolicy = newSTSCache(logger).policyFor

	// Initialize DKIM signer if configured
	if config.DKIM != nil && config.DKIM.PrivateKey != "" {
		signer, err := NewDKIMSigner(config.DKIM)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize DKIM signer: %w", err)
		}
		t.dkimSigner = signer
		logger.Info("DKIM signing enabled",
			zap.String("domain", config.DKIM.Domain),
			zap.String("selector", config.DKIM.Selector))
	}

	return t, nil
}

func (t *SMTPTransport) Type() TransportType {
	return TransportSMTP
}

// Send delivers a message via SMTP
func (t *SMTPTransport) Send(ctx context.Context, msg *Message) (*DeliveryResult, error) {
	t.logger.Debug("Sending email via SMTP",
		zap.Int("recipient_count", len(msg.ToAddresses)+len(msg.CCAddresses)+len(msg.BCCAddresses)))

	result := &DeliveryResult{
		Transport: TransportSMTP,
	}

	// Collect all recipients
	allRecipients := make([]string, 0, len(msg.ToAddresses)+len(msg.CCAddresses)+len(msg.BCCAddresses))
	allRecipients = append(allRecipients, msg.ToAddresses...)
	allRecipients = append(allRecipients, msg.CCAddresses...)
	allRecipients = append(allRecipients, msg.BCCAddresses...)

	if len(allRecipients) == 0 {
		return nil, fmt.Errorf("no recipients specified")
	}

	// Build the raw email message
	rawEmail, serverEncryptedTo, err := t.buildRawEmailReport(ctx, msg)
	if err != nil {
		result.Error = err
		return result, err
	}

	// Apply DKIM signing, selecting the signer by the From: domain so each
	// served domain is signed with its own key (d=<from-domain>).
	if signer := t.dkimSignerFor(msg.FromAddress); signer != nil {
		signedEmail, err := signer.Sign(rawEmail)
		if err != nil {
			t.logger.Warn("DKIM signing failed, sending unsigned",
				zap.String("domain", signer.Domain()), zap.Error(err))
		} else {
			rawEmail = signedEmail
			t.logger.Debug("Email signed with DKIM",
				zap.String("domain", signer.Domain()),
				zap.String("selector", signer.Selector()))
		}
	}

	// Deliver based on mode
	var missed []NotDelivered
	switch t.config.DeliveryMode {
	case DeliveryModeDirect:
		missed = t.sendDirect(ctx, msg.encrypted(), msg.FromAddress, allRecipients, rawEmail)
	case DeliveryModeHybrid:
		missed = t.sendHybrid(ctx, msg.encrypted(), msg.FromAddress, allRecipients, rawEmail)
	default: // DeliveryModeRelay
		if err := t.sendViaSMTP(ctx, msg.FromAddress, allRecipients, rawEmail); err != nil {
			missed = failures(allRecipients, err)
		}
	}

	why := make(map[string]error, len(missed))
	for _, m := range missed {
		why[m.Address] = m.Err
	}
	delivered, unknown := 0, 0
	for _, addr := range allRecipients {
		switch {
		case why[addr] == nil:
			delivered++
		case errors.Is(why[addr], ErrNotKnown):
			unknown++
		}
	}
	if delivered+unknown == 0 {
		result.Error = &DeliveryError{Recipients: missed}
		for _, addr := range allRecipients {
			result.Recipients = append(result.Recipients, RecipientResult{Address: addr, Error: why[addr]})
		}
		return result, result.Error
	}

	// Sent, if only to some of them, or perhaps: reporting that as a failure
	// would make the sender send again, and the others would get it twice.
	result.Success = true
	result.MessageID = msg.MessageID
	for _, addr := range allRecipients {
		if err := why[addr]; err != nil {
			result.Recipients = append(result.Recipients, RecipientResult{Address: addr, Error: err, Unknown: errors.Is(err, ErrNotKnown)})
			continue
		}
		encrypted := deliveredEncrypted(msg, serverEncryptedTo, addr)
		result.Recipients = append(result.Recipients, RecipientResult{
			Address:   addr,
			Success:   true,
			Encrypted: encrypted,
		})
	}

	said := "Email sent to everybody via SMTP"
	if len(missed) > 0 {
		said = "Email sent via SMTP, but not surely to everybody"
	}
	t.logger.Info(said,
		zap.String("message_id", msg.MessageID),
		zap.Int("recipient_count", len(allRecipients)),
		zap.Int("not_delivered", len(allRecipients)-delivered-unknown),
		zap.Int("not_known", unknown))

	return result, nil
}

// ErrServerEncryption means a server-side (NIP-46) encrypted send could not be
// encrypted and was not sent. It never falls back to plaintext.
var ErrServerEncryption = errors.New("server-side encryption failed; the message was not sent")

// deliveredEncrypted reports whether addr received a body it can decrypt. All
// recipients share one message, so being encrypted "for the message" is not
// enough: a pre-encrypted body counts only for the recipients its key is
// wrapped to, and a server-encrypted body only for the one recipient it was
// encrypted to.
func deliveredEncrypted(msg *Message, serverEncryptedTo, addr string) bool {
	if msg.IsPreEncrypted {
		return msg.EncryptedRecipients[addr]
	}
	return serverEncryptedTo != "" && addr == serverEncryptedTo
}

// BuildRawEmail returns the RFC 5322 message Send would deliver for msg,
// without sending it. For tests that check what a recipient receives.
func (t *SMTPTransport) BuildRawEmail(ctx context.Context, msg *Message) ([]byte, error) {
	return t.buildRawEmail(ctx, msg)
}

// buildRawEmail constructs the RFC 5322 formatted email
func (t *SMTPTransport) buildRawEmail(ctx context.Context, msg *Message) ([]byte, error) {
	raw, _, err := t.buildRawEmailReport(ctx, msg)
	return raw, err
}

// buildRawEmailReport is buildRawEmail plus the address the server encrypted
// the body to, if it did (server-side mode encrypts for one recipient only).
func (t *SMTPTransport) buildRawEmailReport(ctx context.Context, msg *Message) ([]byte, string, error) {
	// A blank From produces "From: \r\n", which receiving MTAs treat as a
	// MISSING header — Gmail answers 550 5.7.1 "'From' header is missing" and
	// every MX refuses the message. Fail here, where the cause is obvious,
	// rather than emitting mail that cannot be delivered anywhere.
	if strings.TrimSpace(msg.FromAddress) == "" {
		return nil, "", fmt.Errorf("cannot build message: FromAddress is empty")
	}
	// Every value below lands in a header line. A CR or LF in one would start
	// a header of the caller's choosing (a second From, which DKIM then signs
	// because it signs the bottom-most instance; a Reply-To) or end the header
	// block and replace the body. The API refuses such input; this is the
	// backstop for any other caller.
	//
	// The Message-ID is generated on the caller's message BEFORE taking the
	// sanitised copy: Send reports it back and the sender's Sent copy is stored
	// under it. Generated on the copy, it never reached the caller, every Sent
	// copy was stored with message_id "" and all but the first were dropped.
	if msg.MessageID == "" {
		msg.MessageID = t.generateMessageID(headerSafe(msg.FromAddress))
	}
	msg = headerSafeMessage(msg)

	var sb strings.Builder

	messageID := msg.MessageID

	// Build headers map for signing
	dateStr := time.Now().UTC().Format(time.RFC1123Z)
	headersForSigning := map[string]string{
		"message-id": messageID,
		"date":       dateStr,
		"from":       msg.FromAddress,
		"to":         strings.Join(msg.ToAddresses, ", "),
		"subject":    msg.Subject,
	}

	if len(msg.CCAddresses) > 0 {
		headersForSigning["cc"] = strings.Join(msg.CCAddresses, ", ")
	}

	if msg.InReplyTo != "" {
		headersForSigning["in-reply-to"] = "<" + msg.InReplyTo + ">"
	}

	if len(msg.References) > 0 {
		refs := make([]string, len(msg.References))
		for i, ref := range msg.References {
			refs[i] = "<" + ref + ">"
		}
		headersForSigning["references"] = strings.Join(refs, " ")
	}

	// Standard headers
	fmt.Fprintf(&sb, "Message-ID: <%s>\r\n", messageID)
	fmt.Fprintf(&sb, "Date: %s\r\n", dateStr)
	fmt.Fprintf(&sb, "From: %s\r\n", msg.FromAddress)
	fmt.Fprintf(&sb, "To: %s\r\n", strings.Join(msg.ToAddresses, ", "))

	if len(msg.CCAddresses) > 0 {
		fmt.Fprintf(&sb, "Cc: %s\r\n", strings.Join(msg.CCAddresses, ", "))
	}

	// Note: BCC recipients are not included in headers (that's how BCC works)

	fmt.Fprintf(&sb, "Subject: %s\r\n", msg.Subject)

	// Threading headers
	if msg.InReplyTo != "" {
		fmt.Fprintf(&sb, "In-Reply-To: <%s>\r\n", msg.InReplyTo)
	}
	if len(msg.References) > 0 {
		sb.WriteString(foldIDHeader("References", msg.References))
	}

	// Custom headers
	for k, v := range msg.Headers {
		fmt.Fprintf(&sb, "%s: %s\r\n", k, v)
	}

	// MIME headers
	sb.WriteString("MIME-Version: 1.0\r\n")

	// Determine body content and encryption
	body := msg.Body
	isEncrypted := msg.IsPreEncrypted
	serverEncryptedTo := ""

	// Handle server-side encryption if requested and not pre-encrypted
	if msg.EncryptionRequested && !msg.IsPreEncrypted {
		// Server-side mode encrypts the one body for one recipient's key. It
		// never falls back to plaintext: the user asked for encryption, so a
		// missing key or a failed encrypt stops the send (Email service checks
		// the recipient rules first; this is the backstop).
		if t.encryptor == nil {
			return nil, "", fmt.Errorf("%w: no encryptor configured", ErrServerEncryption)
		}
		if len(msg.ToAddresses) != 1 || len(msg.CCAddresses) != 0 || len(msg.BCCAddresses) != 0 {
			return nil, "", fmt.Errorf("%w: server-side encryption supports exactly one recipient", ErrServerEncryption)
		}
		if len(msg.Attachments) != 0 {
			return nil, "", fmt.Errorf("%w: attachments would be sent unencrypted", ErrServerEncryption)
		}
		addr := msg.ToAddresses[0]
		pubkey := msg.RecipientPubkeys[addr]
		if pubkey == "" {
			return nil, "", fmt.Errorf("%w: no Nostr key for %s", ErrServerEncryption, addr)
		}
		encryptedBody, err := t.encryptor.EncryptEmailBody(ctx, msg.SenderPubkey, pubkey, msg.Body)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrServerEncryption, logsafe.Opaque(err))
		}
		body = encryptedBody
		isEncrypted = true
		serverEncryptedTo = addr

		fmt.Fprintf(&sb, "%s: true\r\n", encryption.HeaderNostrEncrypted)
		fmt.Fprintf(&sb, "%s: %s\r\n", encryption.HeaderNostrSender, msg.SenderPubkey)
		fmt.Fprintf(&sb, "%s: %s\r\n", encryption.HeaderNostrRecipient, pubkey)
		fmt.Fprintf(&sb, "%s: %s\r\n", encryption.HeaderNostrAlgorithm, encryption.AlgorithmNIP44)
	} else if msg.IsPreEncrypted {
		// Pre-encrypted (NIP-07 client-side encryption)
		fmt.Fprintf(&sb, "%s: true\r\n", encryption.HeaderNostrEncrypted)
		if msg.SenderPubkey != "" {
			fmt.Fprintf(&sb, "%s: %s\r\n", encryption.HeaderNostrSender, msg.SenderPubkey)
		}
		// For pre-encrypted, recipient pubkeys should be in the message
		for _, addr := range msg.ToAddresses {
			if pubkey, ok := msg.RecipientPubkeys[addr]; ok && pubkey != "" {
				fmt.Fprintf(&sb, "%s: %s\r\n", encryption.HeaderNostrRecipient, pubkey)
				break
			}
		}
		fmt.Fprintf(&sb, "%s: %s\r\n", encryption.HeaderNostrAlgorithm, encryption.AlgorithmNIP44)
	}

	// Sign the email if a signer is provided (RFC-002)
	if msg.Signer != nil {
		sigHeaders, err := t.signEmail(ctx, headersForSigning, body, msg.Signer)
		if err != nil {
			t.logger.Warn("Failed to sign email, sending unsigned",
				zap.Error(err))
		} else {
			// No nil check: ranging a nil map is a no-op in Go.
			for k, v := range sigHeaders {
				fmt.Fprintf(&sb, "%s: %s\r\n", k, v)
			}
		}
	}

	// Body, optionally wrapped in multipart/mixed with attachment parts.
	if len(msg.Attachments) == 0 {
		t.writeBodyContent(&sb, msg, body, isEncrypted)
	} else {
		boundary := t.generateBoundary()
		fmt.Fprintf(&sb, "Content-Type: multipart/mixed; boundary=\"%s\"\r\n", boundary)
		sb.WriteString("\r\n")
		fmt.Fprintf(&sb, "--%s\r\n", boundary)
		t.writeBodyContent(&sb, msg, body, isEncrypted)
		sb.WriteString("\r\n")
		for _, att := range msg.Attachments {
			fmt.Fprintf(&sb, "--%s\r\n", boundary)
			writeAttachmentPart(&sb, att)
		}
		fmt.Fprintf(&sb, "--%s--\r\n", boundary)
	}

	return []byte(sb.String()), serverEncryptedTo, nil
}

// writeBodyContent writes a self-contained MIME entity (Content-Type + encoding
// + content) for the message body: multipart/alternative (text+HTML) or a
// single base64 text/plain part. Valid both as the top-level content and as a
// nested part inside multipart/mixed.
func (t *SMTPTransport) writeBodyContent(sb *strings.Builder, msg *Message, body string, isEncrypted bool) {
	if msg.HTMLBody != "" && !isEncrypted {
		boundary := t.generateBoundary()
		fmt.Fprintf(sb, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n", boundary)
		sb.WriteString("\r\n")

		fmt.Fprintf(sb, "--%s\r\n", boundary)
		sb.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
		sb.WriteString("Content-Transfer-Encoding: quoted-printable\r\n")
		sb.WriteString("\r\n")
		sb.WriteString(quotedPrintable(body))
		sb.WriteString("\r\n")

		fmt.Fprintf(sb, "--%s\r\n", boundary)
		sb.WriteString("Content-Type: text/html; charset=utf-8\r\n")
		sb.WriteString("Content-Transfer-Encoding: quoted-printable\r\n")
		sb.WriteString("\r\n")
		sb.WriteString(quotedPrintable(msg.HTMLBody))
		sb.WriteString("\r\n")

		fmt.Fprintf(sb, "--%s--\r\n", boundary)
	} else {
		sb.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
		sb.WriteString("Content-Transfer-Encoding: base64\r\n")
		sb.WriteString("\r\n")
		sb.WriteString(wrappedBase64([]byte(body)))
	}
}

// quotedPrintable encodes s as the quoted-printable these parts declare. They
// were written raw, so a literal "=3D" or "=20" decoded into something else at
// the recipient, and long lines broke RFC 5322's 998-byte limit.
func quotedPrintable(s string) string {
	var b strings.Builder
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(s)) // strings.Builder writes never fail
	_ = w.Close()
	return b.String()
}

// wrappedBase64 is base64 broken into 76-character CRLF lines (RFC 2045). A
// single unbroken line exceeded the 998-byte line limit for any body over
// about 750 bytes.
func wrappedBase64(b []byte) string {
	enc := base64.StdEncoding.EncodeToString(b)
	var sb strings.Builder
	for len(enc) > 76 {
		sb.WriteString(enc[:76])
		sb.WriteString("\r\n")
		enc = enc[76:]
	}
	sb.WriteString(enc)
	return sb.String()
}

// headerBreaks turns every line break into a space so a value cannot leave
// its header line.
var headerBreaks = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")

func headerSafe(v string) string { return headerBreaks.Replace(v) }

// maxFoldedLine is the target length of one header line. RFC 5322 asks for
// 78 and forbids more than 998; a long References chain on one line passes
// 998 after 15-20 replies, and servers then refuse the mail or re-wrap it,
// which breaks its DKIM signature.
const maxFoldedLine = 78

// foldIDHeader writes "Name: <id1> <id2> ...\r\n", folding with CRLF and a
// space between ids so no line passes maxFoldedLine unless one id alone does.
// A reader unfolds it back to the ids joined by single spaces, which is the
// value the Nostr signature covers.
func foldIDHeader(name string, ids []string) string {
	var b strings.Builder
	b.WriteString(name + ":")
	lineLen := len(name) + 1
	for _, id := range ids {
		tok := "<" + id + ">"
		if lineLen > len(name)+1 && lineLen+1+len(tok) > maxFoldedLine {
			b.WriteString("\r\n")
			lineLen = 0
		}
		b.WriteString(" " + tok)
		lineLen += 1 + len(tok)
	}
	b.WriteString("\r\n")
	return b.String()
}

// messageIDs turns In-Reply-To / References input into bare message ids,
// ready to be wrapped in one pair of angle brackets. Callers pass ids as
// stored, which may already carry brackets, or several ids in one string.
// Anything that is not a single id-left@id-right token is dropped, and an id
// given twice is kept once, first place wins.
func messageIDs(vs ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range vs {
		for _, tok := range strings.Fields(headerSafe(v)) {
			id := strings.Trim(tok, "<>")
			if id == "" || strings.ContainsAny(id, "<>") || strings.Count(id, "@") != 1 ||
				strings.HasPrefix(id, "@") || strings.HasSuffix(id, "@") || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func headerSafeList(vs []string) []string {
	if vs == nil {
		return nil
	}
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = headerSafe(v)
	}
	return out
}

// headerSafeMessage returns a shallow copy of msg whose header-bound fields
// cannot break out of their header line. Attachment names also lose double
// quotes, which would otherwise close the quoted MIME parameter.
func headerSafeMessage(msg *Message) *Message {
	m := *msg
	m.FromAddress = headerSafe(m.FromAddress)
	m.ToAddresses = headerSafeList(m.ToAddresses)
	m.CCAddresses = headerSafeList(m.CCAddresses)
	m.BCCAddresses = headerSafeList(m.BCCAddresses)
	m.Subject = headerSafe(m.Subject)
	inReplyTo := messageIDs(m.InReplyTo)
	m.InReplyTo = ""
	if len(inReplyTo) > 0 {
		m.InReplyTo = inReplyTo[0]
	}
	m.References = messageIDs(m.References...)
	m.MessageID = strings.Trim(strings.TrimSpace(headerSafe(m.MessageID)), "<>")
	if m.Headers != nil {
		h := make(map[string]string, len(m.Headers))
		for k, v := range m.Headers {
			h[headerSafe(k)] = headerSafe(v)
		}
		m.Headers = h
	}
	if m.Attachments != nil {
		atts := make([]Attachment, len(m.Attachments))
		for i, a := range m.Attachments {
			a.Filename = strings.ReplaceAll(headerSafe(a.Filename), `"`, "'")
			a.ContentType = headerSafe(a.ContentType)
			atts[i] = a
		}
		m.Attachments = atts
	}
	return &m
}

// writeAttachmentPart writes one base64 MIME attachment part (headers + body,
// wrapped at 76 columns per RFC 2045).
func writeAttachmentPart(sb *strings.Builder, att Attachment) {
	ct := att.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	fmt.Fprintf(sb, "Content-Type: %s; name=\"%s\"\r\n", ct, att.Filename)
	sb.WriteString("Content-Transfer-Encoding: base64\r\n")
	fmt.Fprintf(sb, "Content-Disposition: attachment; filename=\"%s\"\r\n", att.Filename)
	sb.WriteString("\r\n")
	enc := base64.StdEncoding.EncodeToString(att.Data)
	for i := 0; i < len(enc); i += 76 {
		end := i + 76
		if end > len(enc) {
			end = len(enc)
		}
		sb.WriteString(enc[i:end])
		sb.WriteString("\r\n")
	}
}

// SendRaw delivers an already-serialized RFC 5322 message. Used by the outbound
// queue worker, whose messages were built (and DKIM-signed) when they were
// enqueued — re-building them here would produce a different message than the
// one already accepted. A *DeliveryError names the recipients it did not reach;
// the others have it. Those with ErrNotKnown must never be retried.
func (t *SMTPTransport) SendRaw(ctx context.Context, from string, to []string, message []byte) error {
	return t.sendViaSMTP(ctx, from, to, message)
}

// sendViaSMTP hands the message to the configured relay. See submit for the error.
func (t *SMTPTransport) sendViaSMTP(ctx context.Context, from string, to []string, message []byte) error {
	addr := fmt.Sprintf("%s:%d", t.config.Host, t.config.Port)

	t.logger.Debug("Connecting to SMTP server", zap.String("addr", addr))

	client, err := t.connect(ctx, addr, t.config.Host, true)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	// STARTTLS if configured
	if t.config.UseTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			tlsConfig := &tls.Config{
				ServerName:         t.config.Host,
				InsecureSkipVerify: t.config.InsecureSkipVerify,
			}
			if err := client.StartTLS(tlsConfig); err != nil {
				return fmt.Errorf("STARTTLS failed: %w", err)
			}
		}
	}

	// Authenticate if credentials provided
	if t.config.Username != "" && t.config.Password != "" {
		auth := smtp.PlainAuth("", t.config.Username, t.config.Password, t.config.Host)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("authentication failed: %w", err)
		}
	}

	return submit(client, from, to, message)
}

// CanDeliver checks if this transport can deliver to the given address
// SMTP can deliver to any valid email address
func (t *SMTPTransport) CanDeliver(ctx context.Context, address string) (bool, error) {
	// Basic email format validation
	if !strings.Contains(address, "@") {
		return false, nil
	}
	parts := strings.Split(address, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false, nil
	}
	return true, nil
}

// Health checks if the SMTP server is reachable
func (t *SMTPTransport) Health(ctx context.Context) error {
	addr := fmt.Sprintf("%s:%d", t.config.Host, t.config.Port)

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("cannot connect to SMTP server: %w", err)
	}
	defer func() { _ = conn.Close() }()

	client, err := smtp.NewClient(conn, t.config.Host)
	if err != nil {
		return fmt.Errorf("SMTP handshake failed: %w", err)
	}
	defer func() { _ = client.Close() }()

	return client.Noop()
}

// generateMessageID creates a unique message ID
func (t *SMTPTransport) generateMessageID(from string) string {
	domain := "coldforge.xyz"
	if parts := strings.Split(from, "@"); len(parts) == 2 {
		domain = parts[1]
	}
	return fmt.Sprintf("%d.%s@%s", time.Now().UnixNano(), randomString(8), domain)
}

// generateBoundary creates a MIME boundary string
func (t *SMTPTransport) generateBoundary() string {
	return fmt.Sprintf("----=_Part_%d_%s", time.Now().UnixNano(), randomString(8))
}

// randomString generates a random alphanumeric string
func randomString(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[time.Now().UnixNano()%int64(len(letters))]
		time.Sleep(time.Nanosecond) // Ensure different values
	}
	return string(b)
}

// signEmail signs the email using the provided signer and returns the signature headers
func (t *SMTPTransport) signEmail(ctx context.Context, headers map[string]string, body string, signer signing.Signer) (map[string]string, error) {
	if signer == nil {
		return nil, nil
	}

	// Default headers to sign (RFC-002)
	defaultSignedHeaders := []string{"from", "to", "date", "message-id", "subject"}
	optionalSignedHeaders := []string{"cc", "in-reply-to", "references"}

	// Determine which headers to sign
	var headersToSign []string
	for _, h := range defaultSignedHeaders {
		if _, ok := headers[h]; ok {
			headersToSign = append(headersToSign, h)
		}
	}
	for _, h := range optionalSignedHeaders {
		if _, ok := headers[h]; ok {
			headersToSign = append(headersToSign, h)
		}
	}

	// Sort for deterministic ordering
	sort.Strings(headersToSign)

	// Canonicalize headers
	var parts []string
	for _, name := range headersToSign {
		if value, ok := headers[name]; ok {
			canonicalName := strings.ToLower(name)
			canonicalValue := strings.TrimSpace(value)
			canonicalValue = strings.ReplaceAll(canonicalValue, "\r\n", "\n")
			canonicalValue = strings.ReplaceAll(canonicalValue, "\r", "\n")
			parts = append(parts, fmt.Sprintf("%s:%s", canonicalName, canonicalValue))
		}
	}
	headerBlock := strings.Join(parts, "\n")

	// Canonicalize body
	bodyCanonical := t.canonicalizeBody(body)

	// Hash the body
	bodyHash := sha256.Sum256([]byte(bodyCanonical))

	// Combine headers and body hash
	canonical := append([]byte(headerBlock+"\n"), bodyHash[:]...)

	// Sign
	sig, err := signer.Sign(ctx, canonical)
	if err != nil {
		return nil, fmt.Errorf("failed to sign email: %w", err)
	}

	t.logger.Debug("Email signed successfully",
		zap.String("pubkey", truncatePubkey(signer.PublicKey())),
		zap.Strings("signed_headers", headersToSign))

	return map[string]string{
		signing.HeaderNostrPubkey:        signer.PublicKey(),
		signing.HeaderNostrSig:           sig,
		signing.HeaderNostrSignedHeaders: strings.Join(headersToSign, ";"),
	}, nil
}

// canonicalizeBody applies RFC-002 canonicalization to email body
func (t *SMTPTransport) canonicalizeBody(body string) string {
	// Normalize line endings
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")

	// Trim whitespace at end of each line
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}

	// Remove trailing blank lines
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}

	return strings.Join(lines, "\n")
}

// truncatePubkey truncates a pubkey for logging
func truncatePubkey(pubkey string) string {
	if len(pubkey) <= 16 {
		return pubkey
	}
	return pubkey[:16] + "..."
}

// sendDirect delivers email directly to recipient MX servers. It returns who
// the message did not reach, and why.
func (t *SMTPTransport) sendDirect(ctx context.Context, encrypted bool, from string, to []string, message []byte) []NotDelivered {
	// Group recipients by domain
	byDomain := make(map[string][]string)
	var missed []NotDelivered
	for _, addr := range to {
		parts := strings.Split(addr, "@")
		if len(parts) != 2 {
			missed = append(missed, NotDelivered{Address: addr, Err: errBadAddress})
			continue
		}
		domain := parts[1]
		byDomain[domain] = append(byDomain[domain], addr)
	}

	// Deliver to each domain. Each gets its share of the time that is left, so
	// that one silent server cannot use up everybody else's.
	left := len(byDomain)
	for domain, recipients := range byDomain {
		domainCtx, cancel := shareOfTime(ctx, left)
		missed = append(missed, t.sendToDomain(domainCtx, domain, encrypted, from, recipients, message)...)
		cancel()
		left--
	}

	return missed
}

// sendToDomain tries the mail servers of one domain in order. A recipient is
// passed on to the next server only while no server took the message for them,
// may have taken it, or refused them for good.
func (t *SMTPTransport) sendToDomain(ctx context.Context, domain string, encrypted bool, from string, recipients []string, message []byte) (missed []NotDelivered) {
	mxHosts, err := t.resolveMX(ctx, domain)
	if err != nil {
		t.logger.Warn("MX lookup failed",
			zap.String("domain", domain),
			zap.Error(err))
		return notDelivered(recipients, err)
	}

	policy := t.tlsPolicy(ctx, domain)

	open := notDelivered(recipients, errNoMailServer)
	for i, host := range mxHosts {
		if len(open) == 0 || (i > 0 && ctx.Err() != nil) {
			break
		}
		to := make([]string, len(open))
		for i, r := range open {
			to[i] = r.Address
		}
		var err error
		if policy.allows(host) {
			hostCtx, cancel := shareOfTime(ctx, len(mxHosts)-i)
			err = t.toHost(hostCtx, fmt.Sprintf("%s:25", host), hostRule{ours: t.isOurs(domain, host), verified: policy != nil, noFallback: encrypted}, from, to, message)
			cancel()
		} else {
			metrics.OutboundTLSTotal.WithLabelValues("refused").Inc()
			err = fmt.Errorf("%w: %s is not in it", errTLSPolicy, host)
		}

		open = nil
		failed := failures(to, err)
		for _, f := range failed {
			if final(f.Err) {
				missed = append(missed, f)
			} else {
				open = append(open, f)
			}
		}
		if len(failed) > 0 {
			t.logger.Warn("A mail server did not take the message for everybody",
				zap.String("mx", host),
				zap.String("domain", domain),
				zap.Int("recipient_count", len(to)),
				zap.Int("failed", len(failed)),
				zap.Error(err))
			continue
		}
		// Without the domain: one person's own domain names them.
		t.logger.Info("Direct delivery successful", zap.Int("recipient_count", len(to)))
	}
	return append(missed, open...)
}

// isOurs reports whether mail to domain at host stays with us: a domain the
// operator configured, or the mail server's own name, which the domains of our
// customers point to.
func (t *SMTPTransport) isOurs(domain, host string) bool {
	if own := t.config.LocalName; own != "localhost" && strings.EqualFold(strings.TrimSuffix(host, "."), own) {
		return true
	}
	return slices.ContainsFunc(t.config.LocalDomains, func(d string) bool { return strings.EqualFold(d, domain) })
}

// sendHybrid delivers to local domains directly, others via relay
func (t *SMTPTransport) sendHybrid(ctx context.Context, encrypted bool, from string, to []string, message []byte) []NotDelivered {
	var localRecipients, remoteRecipients []string

	localDomains := make(map[string]bool)
	for _, d := range t.config.LocalDomains {
		localDomains[strings.ToLower(d)] = true
	}

	for _, addr := range to {
		parts := strings.Split(addr, "@")
		if len(parts) != 2 {
			remoteRecipients = append(remoteRecipients, addr)
			continue
		}
		domain := strings.ToLower(parts[1])
		if localDomains[domain] {
			localRecipients = append(localRecipients, addr)
		} else {
			remoteRecipients = append(remoteRecipients, addr)
		}
	}

	// Deliver local recipients directly
	missed := t.sendDirect(ctx, encrypted, from, localRecipients, message)

	// Deliver remote recipients via relay
	if len(remoteRecipients) > 0 {
		if err := t.sendViaSMTP(ctx, from, remoteRecipients, message); err != nil {
			missed = append(missed, failures(remoteRecipients, err)...)
		}
	}

	return missed
}

// sendToHost sends to a specific SMTP host. See submit for the error.
//
// The connection is encrypted whenever the server offers it, also with a
// certificate that does not check out: many mail servers have one, and it is
// still better than plain text. Only a domain that publishes a policy is held
// to a verified certificate. When encrypting fails, one new connection without
// it is tried, unless the policy or the message forbids that.
func (t *SMTPTransport) sendToHost(ctx context.Context, addr string, rule hostRule, from string, to []string, message []byte) error {
	t.logger.Debug("Connecting to SMTP host", zap.String("addr", addr))

	host := strings.Split(addr, ":")[0]
	client, err := t.connect(ctx, addr, host, rule.ours)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	result, err := startTLS(client, host, rule)
	if errors.Is(err, errTLS) && !rule.verified && !rule.noFallback {
		t.logger.Debug("Encrypting failed, sending without", zap.String("mx", host), zap.Error(err))
		_ = client.Close()
		plain, err := t.connect(ctx, addr, host, rule.ours)
		if err != nil {
			return err
		}
		defer func() { _ = plain.Close() }()
		metrics.OutboundTLSTotal.WithLabelValues("plain_after_failure").Inc()
		return submit(plain, from, to, message)
	}
	metrics.OutboundTLSTotal.WithLabelValues(result).Inc()
	if err != nil {
		return err
	}
	return submit(client, from, to, message)
}

// connect opens an SMTP conversation that ends when the time of ctx is over,
// however silent the server is. A server that is not ours is named by the
// recipient's domain, so by a stranger, and must have a public address:
// otherwise that domain could make us talk to machines inside our network.
func (t *SMTPTransport) connect(ctx context.Context, addr, host string, ours bool) (*smtp.Client, error) {
	dialer := &net.Dialer{Timeout: t.config.Timeout}
	if !ours {
		dialer.Control = encryption.PublicOnly
	}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("failed to connect: %w", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(maxConversation)
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("failed to limit the connection: %w", err)
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("failed to create SMTP client: %w", err)
	}
	if err := client.Hello(t.config.LocalName); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("HELO failed: %w", err)
	}
	return client, nil
}
