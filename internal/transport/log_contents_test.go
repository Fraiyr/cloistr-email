package transport

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// A refusal is logged by its code and the recipient's domain: not who it was,
// and not what the other server wrote.
func TestARefusalIsLoggedWithoutTheOtherServersWords(t *testing.T) {
	var b bytes.Buffer
	logger := zap.New(logsafe.Wrap(zapcore.NewCore(
		zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig()), zapcore.AddSync(&b), zapcore.DebugLevel)))
	got, _ := sendToLogging(t, logger, 5*time.Second, map[string][]*fakeMX{"a.test": {newFakeMX(t, "ok")}}, bob, "nobody@a.test")
	if got["nobody@a.test"].Error == nil || !strings.Contains(got["nobody@a.test"].Error.Error(), "No such user") {
		t.Fatalf("the sender no longer learns why: %+v", got["nobody@a.test"])
	}
	for _, must := range []string{"answer 550", `"domain": "a.test"`, `"failed": 1`} {
		if !strings.Contains(b.String(), must) {
			t.Errorf("the log lacks %s:\n%s", must, b.String())
		}
	}
	for _, bad := range []string{"bob", "nobody", "No such user", "5.1.1"} {
		if strings.Contains(b.String(), bad) {
			t.Errorf("%q is in the log:\n%s", bad, b.String())
		}
	}
}

// Somebody's own domain names them, so a delivery that works is logged without it.
func TestASuccessIsLoggedWithoutTheDomain(t *testing.T) {
	var b bytes.Buffer
	logger := zap.New(logsafe.Wrap(zapcore.NewCore(
		zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig()), zapcore.AddSync(&b), zapcore.InfoLevel)))
	if got, err := sendToLogging(t, logger, 5*time.Second, map[string][]*fakeMX{"a.test": {newFakeMX(t, "ok")}}, bob); err != nil || got[bob].Error != nil {
		t.Fatalf("not delivered: %v, %+v", err, got[bob])
	}
	if !strings.Contains(b.String(), "Direct delivery successful") {
		t.Errorf("the delivery is not logged:\n%s", b.String())
	}
	if strings.Contains(b.String(), "a.test") {
		t.Errorf("the domain is in the log:\n%s", b.String())
	}
}

// What the other server answers to STARTTLS is its own text.
func TestAnEncryptionFailureIsLoggedWithoutTheOtherServersWords(t *testing.T) {
	for _, verified := range []bool{true, false} {
		ours, theirs := net.Pipe()
		go func() {
			r := bufio.NewReader(theirs)
			_, _ = fmt.Fprint(theirs, "220 hi\r\n")
			for {
				line, err := r.ReadString('\n')
				switch {
				case err != nil:
					return
				case strings.HasPrefix(line, "EHLO"):
					_, _ = fmt.Fprint(theirs, "250-hi\r\n250 STARTTLS\r\n")
				default:
					_, _ = fmt.Fprint(theirs, "454 Winifred has no certificate\r\n")
				}
			}
		}()
		client, err := smtp.NewClient(ours, "mx.a.test")
		if err != nil {
			t.Fatal(err)
		}
		_, err = startTLS(client, "mx.a.test", hostRule{verified: verified})
		_ = theirs.Close()
		_ = ours.Close()
		if err == nil || !strings.Contains(err.Error(), "Winifred") {
			t.Fatalf("the error itself lost the answer: %v", err)
		}
		if got := logsafe.Error(err); strings.Contains(got, "Winifred") || !strings.Contains(got, "answer 454") {
			t.Errorf("logged as %q", got)
		}
		var code *textproto.Error
		if errors.As(err, &code) {
			t.Error("the answer to STARTTLS would count as an answer about the recipient")
		}
	}
}
