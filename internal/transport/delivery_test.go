package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"testing"

	"go.uber.org/zap"
)

// directTo is a direct-delivery transport whose mail servers answer as told.
func directTo(t *testing.T, mx map[string][]string, answers map[string]error) (*SMTPTransport, *[]string) {
	t.Helper()
	tr, err := NewSMTPTransport(&SMTPConfig{DeliveryMode: DeliveryModeDirect}, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	tr.tlsPolicy = func(context.Context, string) *stsPolicy { return nil }
	tr.resolveMX = func(_ context.Context, domain string) ([]string, error) {
		if hosts, ok := mx[domain]; ok {
			return hosts, nil
		}
		return nil, fmt.Errorf("failed to resolve MX: %w", &net.DNSError{IsNotFound: true})
	}
	tr.toHost = func(_ context.Context, addr string, _ hostRule, _ string, to []string, _ []byte) error {
		if err := answers[strings.TrimSuffix(addr, ":25")]; err != nil {
			return fmt.Errorf("RCPT TO failed: %w", err)
		}
		got = append(got, to...)
		return nil
	}
	return tr, &got
}

func message(to ...string) *Message {
	return &Message{FromAddress: "me@cloistr.xyz", ToAddresses: to[:1], CCAddresses: to[1:], Subject: "s", Body: "b", MessageID: "<1@cloistr.xyz>"}
}

// A first mail server that is down is ordinary; the message arrived.
func TestSecondMailServerAcceptsIsDelivered(t *testing.T) {
	tr, got := directTo(t, map[string][]string{"a.test": {"mx1", "mx2"}}, map[string]error{"mx1": errors.New("connection refused")})
	res, err := tr.Send(context.Background(), message("bob@a.test"))
	if err != nil || !res.Success || !res.Recipients[0].Success {
		t.Fatalf("delivered by the second server, but reported as failed: %v %+v", err, res)
	}
	if len(*got) != 1 {
		t.Errorf("delivered %v", *got)
	}
}

func TestPartlyDeliveredNamesWhoDidNotGetIt(t *testing.T) {
	tr, got := directTo(t, map[string][]string{"a.test": {"mxa"}, "b.test": {"mxb"}},
		map[string]error{"mxb": &textproto.Error{Code: 451, Msg: "4.7.1 Greylisted"}})
	res, err := tr.Send(context.Background(), message("bob@a.test", "eve@b.test", "bad@@address"))
	if err != nil || !res.Success {
		t.Fatalf("one recipient got it, so it was sent: %v", err)
	}
	ok := map[string]bool{}
	for _, r := range res.Recipients {
		ok[r.Address] = r.Success
		if r.Success != (r.Error == nil) {
			t.Errorf("%s: success %v with error %v", r.Address, r.Success, r.Error)
		}
	}
	if len(ok) != 3 || !ok["bob@a.test"] || ok["eve@b.test"] || ok["bad@@address"] {
		t.Errorf("results %v", ok)
	}
	if len(*got) != 1 || (*got)[0] != "bob@a.test" {
		t.Errorf("delivered to %v", *got)
	}
}

func TestDeliveredToNobodyIsAnError(t *testing.T) {
	tr, _ := directTo(t, map[string][]string{"a.test": {"mxa"}}, map[string]error{"mxa": &textproto.Error{Code: 550, Msg: "no"}})
	res, err := tr.Send(context.Background(), message("bob@a.test", "x@gone.test"))
	var d *DeliveryError
	if !errors.As(err, &d) || len(d.Recipients) != 2 || res.Success {
		t.Fatalf("err %v, result %+v", err, res)
	}
}

func TestReasonInPlainWords(t *testing.T) {
	for _, c := range []struct {
		err   error
		want  string
		later bool
	}{
		{&textproto.Error{Code: 451, Msg: "4.7.1 Greylisted"}, "asked us to try again later", true},
		{&textproto.Error{Code: 550, Msg: "5.1.1 No such\r\n user"}, "refused it: 5.1.1 No such user", false},
		{&net.DNSError{IsNotFound: true}, "no mail server was found", false},
		{&net.DNSError{IsTimeout: true}, "could not be reached", true},
		{errors.New("dial tcp: i/o timeout"), "could not be reached", true},
		{errBadAddress, "not an email address", false},
	} {
		got, later := Reason(fmt.Errorf("wrapped: %w", c.err))
		if !strings.Contains(got, c.want) || later != c.later {
			t.Errorf("%v: %q, later %v", c.err, got, later)
		}
	}
	if got, _ := Reason(&textproto.Error{Code: 554, Msg: strings.Repeat("é", 500)}); len([]rune(got)) > 240 {
		t.Errorf("a long answer is not shortened: %d", len([]rune(got)))
	}
}
