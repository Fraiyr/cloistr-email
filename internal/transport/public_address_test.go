package transport

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/encryption"
)

// The mail server is named by the recipient's domain. It must not lead into our
// own network, unless the domain or the server is ours.
func TestMailServerInsideOurNetwork(t *testing.T) {
	f := newFakeMX(t, "ok")
	_, port, err := net.SplitHostPort(f.addr)
	if err != nil {
		t.Fatal(err)
	}
	send := func(local []string, name, mx string) error {
		tr, err := NewSMTPTransport(&SMTPConfig{DeliveryMode: DeliveryModeDirect, Timeout: time.Second, LocalDomains: local, LocalName: name}, nil, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		tr.tlsPolicy = func(context.Context, string) *stsPolicy { return nil }
		tr.resolveMX = func(context.Context, string) ([]string, error) { return []string{mx}, nil }
		tr.toHost = func(ctx context.Context, addr string, rule hostRule, from string, to []string, m []byte) error {
			return tr.sendToHost(ctx, net.JoinHostPort(strings.TrimSuffix(addr, ":25"), port), rule, from, to, m)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err = tr.Send(ctx, message(bob))
		return err
	}

	// localhost is a name whose address is checked after the lookup.
	for _, mx := range []string{"127.0.0.1", "localhost", "10.0.0.1", "192.168.1.1", "169.254.169.254"} {
		err := send([]string{"other.test"}, "", mx)
		var d *DeliveryError
		if !errors.As(err, &d) || !errors.Is(d.Recipients[0].Err, encryption.ErrNotPublic) {
			t.Errorf("%s: %v", mx, err)
			continue
		}
		if text, later := Reason(d.Recipients[0].Err); later || strings.Contains(text, mx) {
			t.Errorf("%s: the sender reads %q, later %v", mx, text, later)
		}
	}
	if f.has() != "" {
		t.Fatalf("our own machine was given %q", f.has())
	}

	if err := send([]string{"A.test"}, "", "127.0.0.1"); err != nil {
		t.Errorf("our own domain: %v", err)
	}
	if err := send(nil, "localhost", "localhost"); err == nil {
		t.Error("the default name was taken for our own server")
	}
	if err := send([]string{"xa.test", "test"}, "", "127.0.0.1"); err == nil {
		t.Error("a domain that only looks like ours was accepted")
	}
}
