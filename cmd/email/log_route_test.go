package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/logsafe"
	"github.com/gorilla/mux"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// A request is logged by its route: the address asked for can hold anything.
func TestRequestsAreLoggedByRoute(t *testing.T) {
	var b bytes.Buffer
	logger := zap.New(logsafe.Wrap(zapcore.NewCore(
		zapcore.NewConsoleEncoder(zap.NewDevelopmentEncoderConfig()), zapcore.AddSync(&b), zapcore.DebugLevel)))
	r := mux.NewRouter()
	r.Use(loggingMiddleware(logger))
	r.HandleFunc("/contacts/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })

	req := httptest.NewRequest(http.MethodGet, "/contacts/ann-smith?search=walter", nil)
	r.ServeHTTP(httptest.NewRecorder(), req)
	line := b.String()
	if !strings.Contains(line, `"route": "/contacts/{id}"`) || !strings.Contains(line, `"status": 418`) {
		t.Errorf("the route or the status is missing: %s", line)
	}
	for _, bad := range []string{"ann-smith", "walter", "192.0.2."} { // the last is httptest's caller
		if strings.Contains(line, bad) {
			t.Errorf("%q is in the log: %s", bad, line)
		}
	}
}
