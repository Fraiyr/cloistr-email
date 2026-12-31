package transport

import (
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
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

var (
	errBadAddress   = errors.New("not an email address")
	errNoMailServer = errors.New("no mail server for this domain")
)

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
	case errors.Is(err, errBadAddress):
		return "this is not an email address", false
	case errors.As(err, &answer) && answer.Code >= 500:
		return "their mail server refused it: " + oneLine(answer.Msg), false
	case errors.As(err, &answer):
		return "their mail server asked us to try again later", true
	case errors.As(err, &dns) && dns.IsNotFound:
		return "no mail server was found for this address", false
	default:
		return "their mail server could not be reached", true
	}
}

// oneLine shortens another server's answer for display.
func oneLine(s string) string {
	r := []rune(strings.ToValidUTF8(strings.Join(strings.Fields(s), " "), ""))
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return string(r)
}
