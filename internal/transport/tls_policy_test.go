package transport

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// selfSigned is a certificate for 127.0.0.1 that only roots vouches for.
func selfSigned(t *testing.T) (cert tls.Certificate, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots = x509.NewCertPool()
	roots.AddCert(parsed)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, roots
}

func TestEncryptionToOtherMailServers(t *testing.T) {
	cert, roots := selfSigned(t)
	policy := &stsPolicy{mx: []string{"mx1"}}
	for _, c := range []struct {
		name      string
		how       string
		policy    *stsPolicy
		trusted   bool
		encrypted bool // the message
		arrives   bool
		safe      bool // over an encrypted connection
	}{
		{name: "certificate does not check out", how: "tls", arrives: true, safe: true},
		{name: "the same, encrypted message", how: "tls", encrypted: true, arrives: true, safe: true},
		{name: "good certificate", how: "tls", trusted: true, arrives: true, safe: true},
		{name: "policy, good certificate", how: "tls", policy: policy, trusted: true, arrives: true, safe: true},
		{name: "policy, certificate does not check out", how: "tls", policy: policy},
		{name: "policy, no encryption offered", how: "ok", policy: policy},
		{name: "policy, broken encryption", how: "broken", policy: policy},
		{name: "policy names other servers", how: "tls", policy: &stsPolicy{mx: []string{"mx2"}}, trusted: true},
		{name: "broken encryption", how: "broken", arrives: true},
		{name: "broken encryption, encrypted message", how: "broken", encrypted: true},
		{name: "no encryption offered", how: "ok", arrives: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeMX(t, c.how)
			f.cert = cert
			tr, err := NewSMTPTransport(&SMTPConfig{DeliveryMode: DeliveryModeDirect, Timeout: time.Second}, nil, zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			tr.resolveMX = func(context.Context, string) ([]string, error) { return []string{"mx1"}, nil }
			tr.tlsPolicy = func(context.Context, string) *stsPolicy { return c.policy }
			tr.toHost = func(ctx context.Context, _ string, rule hostRule, from string, to []string, m []byte) error {
				rule.ours = true // it is on this machine
				rule.roots = x509.NewCertPool()
				if c.trusted {
					rule.roots = roots
				}
				return tr.sendToHost(ctx, f.addr, rule, from, to, m)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			m := message(bob)
			m.IsPreEncrypted = c.encrypted
			_, err = tr.Send(ctx, m)
			if arrived := f.has() == bob; arrived != c.arrives || (err == nil) != c.arrives {
				t.Fatalf("arrived %v, error %v, want arrival %v", arrived, err, c.arrives)
			}
			if f.safe != c.safe {
				t.Errorf("encrypted connection %v, want %v", f.safe, c.safe)
			}
			var d *DeliveryError
			if errors.As(err, &d) {
				if text, _ := Reason(d.Recipients[0].Err); !strings.Contains(text, "encrypted connection") {
					t.Errorf("the sender reads %q", text)
				}
			}
		})
	}
}

const enforced = "version: STSv1\r\nmode: enforce\r\nmx: mail.a.test\r\nmx: *.b.test\r\nmax_age: 604800\r\n"

func TestPolicyFile(t *testing.T) {
	p, age, err := parseSTSPolicy(strings.NewReader(enforced))
	if err != nil || age != 7*24*time.Hour {
		t.Fatal(err, age)
	}
	for host, want := range map[string]bool{"mail.a.test": true, "MAIL.a.test.": true, "x.b.test": true, "b.test": false, "x.y.b.test": false, "evil.test": false, "xmail.a.test": false} {
		if p.allows(host) != want {
			t.Errorf("%s: allowed %v", host, !want)
		}
	}
	for _, mode := range []string{"testing", "none"} {
		if p, _, err := parseSTSPolicy(strings.NewReader(strings.Replace(enforced, "enforce", mode, 1))); p != nil || err != nil {
			t.Errorf("%s: %v %v", mode, p, err)
		}
	}
	for _, bad := range []string{"", "<html>", strings.Replace(enforced, "STSv1", "STSv2", 1), strings.Replace(enforced, "604800", "-1", 1), "version: STSv1\nmode: enforce\nmax_age: 60\n"} {
		if p, _, err := parseSTSPolicy(strings.NewReader(bad)); err == nil {
			t.Errorf("%q: taken as %v", bad, p)
		}
	}
}

func TestPolicyIsFetchedAndRemembered(t *testing.T) {
	c := newSTSCache(zap.NewNop())
	now := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return now }
	var records []string
	var txtErr, fetchErr error
	file, fetched, asked := enforced, 0, 0
	c.txt = func(_ context.Context, name string) ([]string, error) {
		asked++
		if name != "_mta-sts.a.test" {
			t.Errorf("asked for %s", name)
		}
		return records, txtErr
	}
	c.fetch = func(context.Context, string) (io.ReadCloser, error) {
		fetched++
		return io.NopCloser(strings.NewReader(file)), fetchErr
	}
	has := func(what string, want bool, wantFetched int) {
		t.Helper()
		if got := c.policyFor(context.Background(), "A.test") != nil; got != want || fetched != wantFetched {
			t.Errorf("%s: policy %v, fetched %d; want %v, %d", what, got, fetched, want, wantFetched)
		}
	}
	later := func(d time.Duration) { now = now.Add(d) }

	txtErr = &net.DNSError{IsNotFound: true}
	has("no record", false, 0)
	has("asked again at once", false, 0)
	if asked != 1 {
		t.Errorf("asked %d times", asked)
	}
	later(stsNoneFor)
	records, txtErr, fetchErr = []string{"v=STSv1; id=1;"}, nil, errors.New("down")
	has("file cannot be fetched", false, 1)
	later(stsNoneFor)
	fetchErr = nil
	has("fetched", true, 2)
	later(stsNoneFor)
	has("same id", true, 2)
	later(stsNoneFor)
	records, txtErr = nil, &net.DNSError{IsNotFound: true}
	has("record hidden, policy still valid", true, 2)
	later(stsNoneFor)
	records, txtErr, fetchErr = []string{"v=STSv1; id=2"}, nil, errors.New("down")
	has("new one cannot be fetched, old still valid", true, 3)
	later(stsNoneFor)
	fetchErr, file = nil, strings.Replace(enforced, "enforce", "none", 1)
	has("taken back", false, 4)
	file = enforced
	later(stsNoneFor)
	records = []string{"v=STSv1; id=3"}
	has("again", true, 5)
	later(8 * 24 * time.Hour)
	records, txtErr = nil, &net.DNSError{IsNotFound: true}
	has("run out", false, 5)

	asked = 0
	for _, internal := range []string{"10.0.0.1", "localhost", "x.svc", "a.test:8080", "a.test/x"} {
		if c.policyFor(context.Background(), internal) != nil || asked != 0 {
			t.Errorf("%s was looked up", internal)
		}
	}
}
