package logsafe

import (
	"bytes"
	"crypto/x509"
	"errors"
	"fmt"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lib/pq"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	key  = "4c5859ec20a246c59f58bfa6a4793dd2214b13d39e0274814d3b80da0624f5ea"
	npub = "npub1f3v9nmpq5frvt86ch7n2g7faygs5ky7nncp8fq2d8wqd5p3y7h4q0s8v2m"
	nsec = "nsec1vl029mgpspedva04g90vltkh6fvh240zqtv9k0t9af8935ke9laqsnlfe5"
)

func capture() (*zap.Logger, *bytes.Buffer) {
	var b bytes.Buffer
	enc := zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig())
	return zap.New(Wrap(zapcore.NewCore(enc, zapcore.AddSync(&b), zapcore.DebugLevel))), &b
}

func TestFieldsNotOnTheListAreHidden(t *testing.T) {
	l, b := capture()
	l.With(zap.String("subject", "Scan results")).Info("x",
		zap.String("filename", "scan.pdf"), zap.Strings("to", []string{"ann@example.org"}),
		zap.Any("anything", map[string]string{"a": "ann"}), zap.ByteString("raw", []byte("ann")),
		zap.Stringer("s", bytes.NewBufferString("ann")), zap.Int("size", 7))
	for _, bad := range []string{"Scan", "scan", "ann"} {
		if strings.Contains(b.String(), bad) {
			t.Errorf("%q is in the log: %s", bad, b)
		}
	}
	if !strings.Contains(b.String(), `"size": 7`) {
		t.Errorf("the number is gone: %s", b)
	}
}

func TestKeysAreShortened(t *testing.T) {
	for in, want := range map[string]string{
		key: "4c5859ec...", key[:16] + "...": "4c5859ec...", npub: "npub1f3v9nmp...", nsec: "...", "": "",
	} {
		l, b := capture()
		l.Info("x", zap.String("user_pubkey", in))
		if !strings.Contains(b.String(), `{"user_pubkey": "`+want+`"}`) {
			t.Errorf("%q is logged as %s", in, b)
		}
	}
}

func TestTextIsCleaned(t *testing.T) {
	uuid := "9f0c1f1e-52a1-4c3e-9a5e-0d6c2b7a1f00"
	for in, want := range map[string]string{
		"to ann.b+c@mail.example.org now":                           "to [address] now",
		"redis://app:pw@cache:6379/0":                               "redis://cache:6379",
		"GET https://a.test/.well-known/nostr.json?name=ann failed": "GET https://a.test failed",
		"bunker://" + key + "?relay=wss://r&secret=abc":             "bunker://4c5859ec...",
		"host=db password=pw1 user=x":                               "host=db password=[hidden] user=x",
		"Authorization: Bearer abcdefghijklmnop.qrst":               "Authorization=[hidden]",
		"Authorization: Basic YW5uOnB3":                             "Authorization=[hidden]",
		"sent Bearer abcdefghijklmnop.qrst":                         "sent Bearer [hidden]",
		"wrong password: pw1 for x":                                 "wrong password=[hidden] for x",
		"secret = pw1":                                              "secret=[hidden]",
		"from 2a02::5 now":                                          "from 2a02::/48 now",
		"dial tcp [2a02::5]:25: refused":                            "dial tcp [2a02::/48]:25: refused",
		"peer 2a02::5: refused":                                     "peer 2a02::/48: refused",
		"host:2a02::5":                                              "host:2a02::/48",
		"from ::ffff:203.0.113.77 now":                              "from 203.0.113.0/24 now",
		"listening on ::1 and [::]:25":                              "listening on ::1 and [::]:25",
		"key " + key:                                                "key 4c5859ec...",
		npub:                                                        "npub1f3v9nmp...",
		"x " + nsec:                                                 "x nsec1[hidden]",
		"id " + uuid:                                                "id " + uuid,
		"dial tcp 203.0.113.77:25":                                  "dial tcp 203.0.113.0/24:25",
		"from 2001:db8:1:2::9 now":                                  "from 2001:db8:1::/48 now",
		"SMTP server took it at 10:20:30, TestHandlerNameThatIsVeryLongIndeed": "SMTP server took it at 10:20:30, TestHandlerNameThatIsVeryLongIndeed",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q)\n got %q\nwant %q", in, got, want)
		}
	}
	if n := len(Text(strings.Repeat("ä ", 999))); n > maxText+3 {
		t.Errorf("a text of %d bytes is logged", n)
	}
}

func TestErrorsLoseTheForeignPart(t *testing.T) {
	answer := &textproto.Error{Code: 550, Msg: "5.1.1 Ann Smith has left, see Scan results"}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"mail server": {fmt.Errorf("RCPT TO failed for %s: %w", "ann@example.org", answer), "RCPT TO failed for [address]: answer 550"},
		"joined":      {errors.Join(errors.New("first"), fmt.Errorf("b: %w", answer)), "first\nb: answer 550"},
		"database":    {fmt.Errorf("save: %w", &pq.Error{Code: "23505", Message: "Ann", Constraint: "emails_pkey"}), "save: database error 23505 on emails_pkey"},
		"foreign":     {fmt.Errorf("bunker error: %w", Foreign("Ann said no")), "bunker error: [hidden]"},
		"opaque":      {fmt.Errorf("not known: %w", Opaque(fmt.Errorf("x: %w", answer))), "not known: x: answer 550"},
		"quoted":      {fmt.Errorf("invalid name %q, '%s' is reserved", `Ann "S"`, "ann"), "invalid name [hidden], [hidden] is reserved"},
		"certificate": {fmt.Errorf("tls: %w", x509.HostnameError{Certificate: &x509.Certificate{DNSNames: []string{"ann-smith.example"}}, Host: "mx.a.test"}), "tls: the certificate is for another name"},
		"reworded":    {reworded{answer}, "answer 550"},
	} {
		if got := Error(c.err); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	var found *textproto.Error
	if errors.As(Opaque(answer), &found) {
		t.Error("the original can be found in an opaque error")
	}
}

type reworded struct{ err error }

func (r reworded) Error() string { return "Ann Smith has left" }
func (r reworded) Unwrap() error { return r.err }

func TestMessageIDs(t *testing.T) {
	for in, want := range map[string]string{
		"1767290000000000000.aB3dE6gH@ann-smith.example":     "1767290000000000000.aB3dE6gH",
		"<9f0c1f1e-52a1-4c3e-9a5e-0d6c2b7a1f00@cloistr.xyz>": "9f0c1f1e-52a1-4c3e-9a5e-0d6c2b7a1f00",
	} {
		if got := messageID(in); got != want {
			t.Errorf("messageID(%q) = %q, want %q", in, got, want)
		}
	}
	if got := messageID("<ann.smith@example.org>"); !strings.HasPrefix(got, "other-") || len(got) != 14 {
		t.Errorf("a foreign id is logged as %q", got)
	}
}

func TestLevel(t *testing.T) {
	for in, want := range map[string]zapcore.Level{
		"debug": zapcore.DebugLevel, "INFO": zapcore.InfoLevel, "warn": zapcore.WarnLevel,
		"": zapcore.InfoLevel, "verbose": zapcore.InfoLevel,
	} {
		l, err := New(in)
		if err != nil {
			t.Fatal(err)
		}
		if want > zapcore.DebugLevel && l.Core().Enabled(want-1) || !l.Core().Enabled(want) {
			t.Errorf("level %q does not start at %s", in, want)
		}
	}
}

func TestPanicValueFromTheHTTPServerIsNotLogged(t *testing.T) {
	l, b := capture()
	StdLog(l).Printf("http: panic serving 203.0.113.7:5: Scan results\ngoroutine 7 [running]:\nmain.x(0x1)\n\t/src/main.go:5 +0x1")
	if s := b.String(); strings.Contains(s, "Scan") || !strings.Contains(s, "panic while serving") {
		t.Errorf("log: %s", s)
	}
}

// Everything must go through this package: a logger built elsewhere would
// write what Wrap hides.
func TestNoOtherLoggerIsBuilt(t *testing.T) {
	for _, dir := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, "/logsafe/") {
				return err
			}
			src, err := os.ReadFile(p) //nolint:gosec // our own source files
			for _, bad := range []string{"zap.New(", "zap.NewDevelopment", "zap.NewProduction", "zap.NewExample", "log.New(", "fmt.Println(", "fmt.Printf("} {
				if strings.Contains(string(src), bad) {
					t.Errorf("%s uses %s", p, bad)
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
