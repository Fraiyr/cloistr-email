package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strings"
	"time"
	"unicode"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
)

// NotDelivered is one recipient a message did not reach.
type NotDelivered struct {
	Address string
	Err     error
}

// DeliveryError says who a message did not reach.
type DeliveryError struct {
	Recipients []NotDelivered
}

func (e *DeliveryError) Error() string {
	parts := make([]string, len(e.Recipients))
	for i, r := range e.Recipients {
		parts[i] = fmt.Sprintf("%s: %v", r.Address, r.Err)
	}
	return "not delivered to " + strings.Join(parts, "; ")
}

// LogText says how many were not reached and why, without who it was or the
// other server's words.
func (e *DeliveryError) LogText() string {
	var why []string
	for _, r := range e.Recipients {
		if text := logsafe.Error(r.Err); !slices.Contains(why, text) {
			why = append(why, text)
		}
	}
	return fmt.Sprintf("not delivered to %d recipients: %s", len(e.Recipients), strings.Join(why, "; "))
}

var (
	errBadAddress   = errors.New("not an email address")
	errNoMailServer = errors.New("no mail server for this domain")
	// errRefusedAddress: the server refused this recipient, not the message.
	errRefusedAddress = errors.New("recipient refused")
	// errTLS: no encrypted connection could be made with the server.
	errTLS = errors.New("no encrypted connection")
	// errTLSPolicy: the domain asks for a verified connection to a server it
	// names, and this one is not.
	errTLSPolicy = errors.New("the domain's encryption policy is not met")

	// ErrNotKnown: the server had the whole message and never said whether it
	// took it. Neither another server nor a later try may be used: the recipient
	// could get it twice.
	ErrNotKnown = errors.New("the mail server did not confirm the message")

	// ErrSenderSuspended and ErrNotTried: no mail server was asked. The sender's
	// account may not send, or nobody could tell whether it may.
	ErrSenderSuspended = errors.New("the sender's account is suspended")
	ErrNotTried        = errors.New("not tried")
)

// maxConversation limits an SMTP conversation whose caller set no time limit.
const maxConversation = 5 * time.Minute

// shareOfTime gives the first of n tasks its share of the time left in ctx.
func shareOfTime(ctx context.Context, n int) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok || n < 2 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, time.Until(deadline)/time.Duration(n))
}

// failures says which of the recipients err, from submit, is about.
func failures(to []string, err error) []NotDelivered {
	var some *DeliveryError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &some):
		return some.Recipients
	default:
		return notDelivered(to, err)
	}
}

// final reports whether another server of the same domain must not be tried.
func final(err error) bool {
	var answer *textproto.Error
	return errors.Is(err, ErrNotKnown) ||
		errors.Is(err, errRefusedAddress) && errors.As(err, &answer) && answer.Code >= 500
}

// Refused reports whether err is a server's final no to this very address, as
// opposed to the message, the sender or the moment.
func Refused(err error) bool { return errors.Is(err, errRefusedAddress) && final(err) }

// submit hands over one message. A refused address does not stop the mail for
// the others: a *DeliveryError names who was not reached, and everybody else
// was. Any other error is about all of them.
func submit(client *smtp.Client, from string, to []string, message []byte) error {
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("MAIL FROM failed: %w", err)
	}

	var accepted []string
	var refused []NotDelivered
	for _, recipient := range to {
		err := client.Rcpt(recipient)
		var answer *textproto.Error
		switch {
		case err == nil:
			accepted = append(accepted, recipient)
		case errors.As(err, &answer):
			refused = append(refused, NotDelivered{Address: recipient, Err: fmt.Errorf("%w: %w", errRefusedAddress, err)})
		default:
			return fmt.Errorf("RCPT TO failed: %w", err)
		}
	}
	if len(accepted) > 0 {
		if err := submitData(client, message); err != nil {
			refused = append(refused, notDelivered(accepted, err)...)
		}
	}
	if len(refused) > 0 {
		return &DeliveryError{Recipients: refused}
	}
	return nil
}

func submitData(client *smtp.Client, message []byte) error {
	wc, err := client.Data()
	if err != nil {
		return fmt.Errorf("DATA command failed: %w", err)
	}
	if _, err := wc.Write(message); err != nil {
		// Not closed: that would send the final dot. The caller hangs up, and a
		// server without the dot does not have the message.
		return fmt.Errorf("failed to write message: %w", err)
	}

	// Close sends the final dot and waits for the answer. From here on the
	// server may have the message, and only its answer can say that it does not.
	err = wc.Close()
	var answer *textproto.Error
	switch {
	case err == nil:
	case errors.As(err, &answer) && answer.Code >= 400 && answer.Code < 600:
		return fmt.Errorf("message refused: %w", err)
	case errors.As(err, &answer) && answer.Code >= 200 && answer.Code < 300:
		// Accepted, with another code than 250.
	default:
		return fmt.Errorf("%w: %w", ErrNotKnown, logsafe.Opaque(err))
	}
	_ = client.Quit()
	return nil
}

// NotSent is the result of an attempt that reached nobody because of err.
func NotSent(to []string, err error) []NotDelivered { return notDelivered(to, err) }

func notDelivered(to []string, err error) []NotDelivered {
	out := make([]NotDelivered, len(to))
	for i, a := range to {
		out[i] = NotDelivered{Address: a, Err: err}
	}
	return out
}

// Reason puts a delivery failure in words for the sender, and says whether
// sending again later can help.
func Reason(err error) (text string, later bool) {
	var answer *textproto.Error
	var dns *net.DNSError
	switch {
	case errors.Is(err, ErrNotKnown):
		return "their mail server did not confirm it. It may have arrived. Ask before you send it again", false
	case errors.Is(err, ErrSenderSuspended):
		return "your account is suspended, so it cannot send", false
	case errors.Is(err, ErrNotTried):
		return "Cloistr Mail could not send it", true
	case errors.Is(err, encryption.ErrNotPublic):
		return "their domain names a mail server that cannot be reached from the internet", false
	case errors.Is(err, errTLSPolicy):
		return "their domain accepts mail only over a verified encrypted connection, and their mail server could not give one", true
	case errors.Is(err, errTLS):
		return "no encrypted connection to their mail server was possible, and this message is not sent without one", true
	case errors.Is(err, errBadAddress):
		return "this is not an email address", false
	case errors.As(err, &answer) && answer.Code >= 500:
		return "their mail server refused it: " + oneLine(answer.Msg), false
	case errors.As(err, &answer):
		return "their mail server asked us to try again later", true
	case errors.Is(err, errNoMailServer), errors.As(err, &dns) && dns.IsNotFound:
		return "no mail server was found for this address", false
	default:
		return "their mail server could not be reached", true
	}
}

// oneLine shortens another server's answer for display.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1 // a NUL cannot be stored either
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return string(r)
}
