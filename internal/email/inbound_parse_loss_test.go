package email

import (
	"testing"

	"go.uber.org/zap"
)

// parseRaw parses a message as the receiver does, without a database.
func parseRaw(t *testing.T, headers, body string) *ParsedMessage {
	t.Helper()
	p := NewInboundProcessor(nil, nil, zap.NewNop())
	m, err := p.parseMessage([]byte("From: a@example.org\r\nTo: b@cloistr.xyz\r\n" + headers + "\r\n" + body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return m
}
