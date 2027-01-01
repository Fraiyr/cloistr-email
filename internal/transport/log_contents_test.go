package transport

import (
	"bytes"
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
