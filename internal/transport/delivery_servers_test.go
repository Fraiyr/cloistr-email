package transport

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

// fakeMX is a small mail server on a real connection. how: "ok"; "drop" takes
// the whole message and hangs up before it answers; "mute" takes it and says
// nothing; "cut" hangs up instead of asking for the message; "silent" never
// greets; "later" and "no" answer the finished message with 451 and 554. It
// always refuses nobody@ for good and busy@ for now. "tls" offers encryption
// with cert; "broken" offers it and then fails.
type fakeMX struct {
	addr string
	mu   sync.Mutex
	took []string // recipients of the messages it has in full
	cert tls.Certificate
	safe bool // the last message came over an encrypted connection
}

func (f *fakeMX) has() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.took, " ")
}

func newFakeMX(t *testing.T, how string) *fakeMX {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	t.Cleanup(func() { close(over); _ = l.Close() })
	f := &fakeMX{addr: l.Addr().String()}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.talk(c, how, over)
		}
	}()
	return f
}

func (f *fakeMX) talk(c net.Conn, how string, over <-chan struct{}) {
	defer func() { _ = c.Close() }()
	if how == "silent" {
		<-over
		return
	}
	r := bufio.NewReader(c)
	say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
	var to []string
	encrypted := false
	say("220 hi")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch {
		case strings.HasPrefix(line, "EHLO") && !encrypted && (how == "tls" || how == "broken"):
			say("250-hi\r\n250 STARTTLS")
		case strings.HasPrefix(line, "STARTTLS"):
			say("220 go")
			if how == "broken" {
				say("this is not TLS")
				return
			}
			s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{f.cert}})
			if s.Handshake() != nil {
				return
			}
			c, encrypted = s, true
			r.Reset(c)
		case strings.HasPrefix(line, "RCPT TO:<nobody@"):
			say("550 5.1.1 No such user")
		case strings.HasPrefix(line, "RCPT TO:<busy@"):
			say("450 4.2.1 Busy")
		case strings.HasPrefix(line, "RCPT TO:<"):
			to = append(to, strings.TrimSuffix(strings.TrimPrefix(line, "RCPT TO:<"), ">\r\n"))
			say("250 ok")
		case strings.HasPrefix(line, "DATA"):
			if how == "cut" {
				return
			}
			say("354 go")
			for {
				d, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if d == ".\r\n" {
					break
				}
			}
			switch how {
			case "later":
				say("451 4.3.0 Later")
				continue
			case "no":
				say("554 5.7.1 Spam")
				continue
			}
			f.mu.Lock()
			f.took = append(f.took, to...)
			f.safe = encrypted
			f.mu.Unlock()
			if how == "drop" {
				return
			}
			if how == "mute" {
				<-over
				return
			}
			say("250 taken")
		case strings.HasPrefix(line, "QUIT"):
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// sendTo sends over real connections. mx lists each domain's servers in order.
func sendTo(t *testing.T, limit time.Duration, mx map[string][]*fakeMX, to ...string) (map[string]RecipientResult, error) {
	t.Helper()
	return sendToLogging(t, zap.NewNop(), limit, mx, to...)
}

func sendToLogging(t *testing.T, logger *zap.Logger, limit time.Duration, mx map[string][]*fakeMX, to ...string) (map[string]RecipientResult, error) {
	t.Helper()
	tr, err := NewSMTPTransport(&SMTPConfig{DeliveryMode: DeliveryModeDirect, Timeout: time.Second}, nil, logger)
	if err != nil {
		t.Fatal(err)
	}
	tr.resolveMX = func(_ context.Context, domain string) ([]string, error) {
		var hosts []string
		for _, f := range mx[domain] {
			hosts = append(hosts, f.addr)
		}
		return hosts, nil
	}
	tr.tlsPolicy = func(context.Context, string) *stsPolicy { return nil }
	tr.toHost = func(ctx context.Context, addr string, rule hostRule, from string, to []string, m []byte) error {
		rule.ours = true // they are on this machine
		return tr.sendToHost(ctx, strings.TrimSuffix(addr, ":25"), rule, from, to, m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	type out struct {
		res *DeliveryResult
		err error
	}
	ch := make(chan out, 1)
	go func() {
		res, err := tr.Send(ctx, message(to...))
		ch <- out{res, err}
	}()
	select {
	case o := <-ch:
		got := map[string]RecipientResult{}
		for _, r := range o.res.Recipients {
			got[r.Address] = r
		}
		return got, o.err
	case <-time.After(limit + 3*time.Second):
		t.Fatal("the send does not end when its time is over")
		return nil, nil
	}
}

const bob = "bob@a.test"

// The server has the message, but its answer is lost: nobody else may get it,
// and it is neither delivered nor failed.
func TestAnswerLostAfterTheMessageIsNotKnown(t *testing.T) {
	for _, how := range []string{"drop", "mute"} {
		for _, servers := range []int{1, 2} {
			first, second := newFakeMX(t, how), newFakeMX(t, "ok")
			got, err := sendTo(t, 2*time.Second, map[string][]*fakeMX{"a.test": ([]*fakeMX{first, second})[:servers]}, bob)
			if err != nil {
				t.Errorf("%s, %d servers: reported as not sent, so it would be sent again: %v", how, servers, err)
			}
			if r := got[bob]; r.Success || !r.Unknown || !errors.Is(r.Error, ErrNotKnown) {
				t.Errorf("%s, %d servers: %+v", how, servers, r)
			}
			if first.has() != bob || second.has() != "" {
				t.Errorf("%s, %d servers: the first has it for %q, the second for %q", how, servers, first.has(), second.has())
			}
		}
	}
}

// Before the message, or with a no after it, the server does not have it, and the
// next one is tried.
func TestARealNoGoesToTheNextServer(t *testing.T) {
	for _, how := range []string{"cut", "later", "no"} {
		second := newFakeMX(t, "ok")
		got, err := sendTo(t, 4*time.Second, map[string][]*fakeMX{"a.test": {newFakeMX(t, how), second}}, bob)
		if err != nil || !got[bob].Success || second.has() != bob {
			t.Errorf("%s: %v %+v, second has %q", how, err, got[bob], second.has())
		}
		if _, err := sendTo(t, 2*time.Second, map[string][]*fakeMX{"a.test": {newFakeMX(t, how)}}, bob); err == nil {
			t.Errorf("%s, only server: reported as sent", how)
		}
	}
}

func TestASilentServerDoesNotHoldUpTheOthers(t *testing.T) {
	silent, second, other := newFakeMX(t, "silent"), newFakeMX(t, "ok"), newFakeMX(t, "ok")
	got, err := sendTo(t, 3*time.Second, map[string][]*fakeMX{
		"a.test": {silent, second}, "b.test": {silent}, "c.test": {other},
	}, bob, "eve@b.test", "joe@c.test")
	if err != nil || !got[bob].Success || !got["joe@c.test"].Success || got["eve@b.test"].Success || got["eve@b.test"].Unknown {
		t.Errorf("%v %+v", err, got)
	}
	if second.has() != bob || other.has() != "joe@c.test" {
		t.Errorf("second has %q, other has %q", second.has(), other.has())
	}
}

// Everybody else at the domain gets the message, and each is told their own reason.
func TestARefusedAddressStopsNobodyElse(t *testing.T) {
	first, second := newFakeMX(t, "ok"), newFakeMX(t, "ok")
	got, err := sendTo(t, 4*time.Second, map[string][]*fakeMX{"a.test": {first, second}}, "nobody@a.test", bob, "busy@a.test")
	if err != nil || !got[bob].Success || got["nobody@a.test"].Success || got["busy@a.test"].Success {
		t.Fatalf("%v %+v", err, got)
	}
	if first.has() != bob || second.has() != "" {
		t.Errorf("first has %q, second has %q", first.has(), second.has())
	}
	if text, later := Reason(got["nobody@a.test"].Error); later || !strings.Contains(text, "No such user") {
		t.Errorf("nobody: %q %v", text, later)
	}
	if !Refused(got["nobody@a.test"].Error) || Refused(got["busy@a.test"].Error) || Refused(got[bob].Error) {
		t.Error("only nobody@ is refused for good")
	}
	if _, later := Reason(got["busy@a.test"].Error); !later {
		t.Error("busy: told as a final no")
	}
	if _, err := sendTo(t, 2*time.Second, map[string][]*fakeMX{"a.test": {first}}, "nobody@a.test"); err == nil {
		t.Error("the only address is refused, but reported as sent")
	}
}

func TestADomainWithoutMailServerIsARealNo(t *testing.T) {
	_, err := sendTo(t, time.Second, nil, bob)
	var d *DeliveryError
	if !errors.As(err, &d) {
		t.Fatal(err)
	}
	if text, later := Reason(d.Recipients[0].Err); later || !strings.Contains(text, "no mail server") {
		t.Errorf("%q %v", text, later)
	}
	// RFC 7505: "." says that the domain takes no mail. It is not a host.
	if hosts := mxRecordsToHosts([]*net.MX{{Host: "."}}); len(hosts) != 0 {
		t.Errorf("null MX: %q", hosts)
	}
}
