package transport

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// Over a real connection: a letter with a long line is taken in whole, one
// beyond the limit is refused for good, and DATA and BDAT answer the same.
func TestLongLines(t *testing.T) {
	for name, c := range map[string]struct {
		line int
		want string
	}{
		"longer than the library takes": {2500, "250"},
		"a page of HTML in one line":    {300_000, "250"},
		"beyond the limit":              {maxLine + 10, "554"},
	} {
		for _, how := range []string{"DATA", "BDAT"} {
			t.Run(name+" "+how, func(t *testing.T) {
				h := &recordingHandler{}
				s := NewSMTPServer(nil, h, validatorFunc(func(string) error { return nil }), zap.NewNop())
				l, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				go func() { _ = s.server.Serve(l) }()
				t.Cleanup(func() { _ = s.server.Close() })
				conn, err := net.Dial("tcp", l.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close() })
				_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
				in := bufio.NewReader(conn)
				answer := func() string {
					for {
						line, err := in.ReadString('\n')
						if err != nil {
							t.Fatal(err)
						}
						if line[3] == ' ' {
							return line
						}
					}
				}
				say := func(what, want string) {
					t.Helper()
					if _, err := conn.Write([]byte(what)); err != nil {
						t.Fatal(err)
					}
					if got := answer(); !strings.HasPrefix(got, want) {
						t.Fatalf("%.20q: %s, want %s", what, got, want)
					}
				}
				answer()
				say("EHLO a.example\r\n", "250")
				say("MAIL FROM:<a@a.example>\r\n", "250")
				say("RCPT TO:<b@cloistr.xyz>\r\n", "250")
				msg := "Subject: x\r\n\r\n" + strings.Repeat("x", c.line) + "\r\n"
				if how == "DATA" {
					say("DATA\r\n", "354")
					say(msg+".\r\n", c.want)
				} else {
					say(fmt.Sprintf("BDAT %d LAST\r\n%s", len(msg), msg), c.want)
				}
				if taken := c.want == "250"; taken && (len(h.got) != 1 || !strings.Contains(h.got[0], msg)) || !taken && len(h.got) != 0 {
					t.Errorf("handed over %d letters", len(h.got))
				}
			})
		}
	}
}
