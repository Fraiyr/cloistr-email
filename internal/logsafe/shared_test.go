package logsafe

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/textproto"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// The shared filter alone lets any text through whose field name it does not
// know, and an error's own words. Ours must stand before it.
func TestServiceLoggerUsesBothFilters(t *testing.T) {
	var out bytes.Buffer
	logger := To(&out, zapcore.InfoLevel)
	logger.Debug("not written at this level")
	logger.With(zap.String("folder_label", "Divorce lawyer")).Warn("m",
		zap.String("label", "Divorce lawyer"), zap.String("listen_addr", "0.0.0.0:8080"),
		zap.String("email_id", "9b7960cb-dfca-43c6-bef6-b57b4615ab18"),
		zap.Error(fmt.Errorf("send: %w", &textproto.Error{Code: 550, Msg: "Winifred Outbox has moved away"})))

	var line map[string]any
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("not one JSON line: %v\n%s", err, out.String())
	}
	for _, private := range []string{"Divorce", "Winifred"} {
		if strings.Contains(out.String(), private) {
			t.Errorf("the line holds %q: %s", private, out.String())
		}
	}
	for key, want := range map[string]any{
		"level": "WARN", "listen_addr": "0.0.0.0:8080", "error": "send: answer 550",
		"email_id": "9b7960cb-dfca-43c6-bef6-b57b4615ab18",
	} {
		if line[key] != want {
			t.Errorf("%s = %v, want %v", key, line[key], want)
		}
	}
	if !strings.Contains(fmt.Sprint(line["caller"]), "shared_test.go") {
		t.Errorf("caller = %v", line["caller"])
	}
}
