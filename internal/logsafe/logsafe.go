// Package logsafe builds the service's logger. Everything the service logs
// passes through Wrap, which lets a text field through only when its name is on
// a list, and cleans what it lets through. A new field is therefore hidden until
// somebody decides that it is harmless.
package logsafe

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	shared "git.aegis-hq.xyz/coldforge/cloistr-common/logsafe"
	"git.aegis-hq.xyz/coldforge/cloistr-common/logsafe/zapsafe"
	"github.com/lib/pq"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// Hidden stands where a value was left out.
const Hidden = "[hidden]"

// maxText bounds a logged text or error, in bytes.
const maxText = 300

// textFields are the text fields that may be logged. Values are still cleaned.
// Not for anything a person or a foreign server writes.
var textFields = map[string]bool{
	// what the service is and how it is set up
	"version": true, "addr": true, "listen_addr": true, "metrics_addr": true,
	"platform_mode": true, "channel": true, "hint": true, "fix": true,
	"relay": true, "relay_url": true, "signer_url": true, "cloistr_me_url": true,
	"internal_discovery": true, "external_discovery": true, "server": true,
	// our own words for what happened
	"method": true, "route": true, "action": true, "mode": true, "source": true,
	"reason": true, "result": true, "spf": true, "dkim": true, "type": true,
	"bounce_type": true, "direction": true, "mechanism": true,
	"rung": true, "from_rung": true, "to_rung": true, "warranted": true,
	// our own ids
	"id": true, "email_id": true, "existing_id": true, "attachment_id": true,
	"email_ref": true, "message_id": true,
	// a domain we serve, or, only when a delivery fails, the recipient's and its
	// mail server: a domain of one's own names a person
	"domain": true, "domains": true, "recipient_domain": true, "mx": true, "selector": true,
	"signed_headers": true,
	// the mail server we refused or slowed down; cleaning shortens it
	"client_ip": true,
}

// keyFields hold somebody's key. Its first 8 characters are logged.
var keyFields = map[string]bool{
	"pubkey": true, "user_id": true, "user_pubkey": true, "sender_pubkey": true,
	"recipient_pubkey": true, "mailbox_pubkey": true, "service_pubkey": true,
	"header_pubkey": true, "nip05_pubkey": true, "npub": true,
}

// New builds the logger for a level such as "info". An unknown level means
// info, so that a typing mistake never makes the service write more.
func New(level string) (*zap.Logger, error) {
	lvl, err := zapcore.ParseLevel(strings.TrimSpace(level))
	if err != nil || strings.TrimSpace(level) == "" {
		lvl = zapcore.InfoLevel
	}
	return To(os.Stdout, lvl), nil
}

// To is the service's logger for lvl and above. It writes JSON lines to w. Two filters stand in a row: ours, which hides
// every text field that is not on the list and knows a foreign server's words in
// an error, and then the one all Cloistr services share, which knows names and
// shapes that are never to be written.
func To(w io.Writer, lvl zapcore.Level) *zap.Logger {
	from := slog.LevelInfo
	switch {
	case lvl <= zapcore.DebugLevel:
		from = slog.LevelDebug
	case lvl == zapcore.WarnLevel:
		from = slog.LevelWarn
	case lvl > zapcore.WarnLevel:
		from = slog.LevelError
	}
	return zap.New(Wrap(zapsafe.ZapCore(shared.New(w, from))), zap.AddCaller(), zap.AddStacktrace(zapcore.ErrorLevel))
}

// Wrap returns a core that hides and cleans before core writes.
func Wrap(core zapcore.Core) zapcore.Core { return &safeCore{core} }

type safeCore struct{ zapcore.Core }

func (c *safeCore) With(fields []zapcore.Field) zapcore.Core {
	return &safeCore{c.Core.With(cleanFields(fields))}
}

func (c *safeCore) Check(e zapcore.Entry, ce *zapcore.CheckedEntry) *zapcore.CheckedEntry {
	if c.Enabled(e.Level) {
		return ce.AddCore(e, c)
	}
	return ce
}

func (c *safeCore) Write(e zapcore.Entry, fields []zapcore.Field) error {
	e.Message = Text(e.Message)
	return c.Core.Write(e, cleanFields(fields))
}

func cleanFields(in []zapcore.Field) []zapcore.Field {
	out := make([]zapcore.Field, 0, len(in))
	for _, f := range in {
		out = append(out, cleanField(f))
	}
	return out
}

func cleanField(f zapcore.Field) zapcore.Field {
	switch f.Type {
	case zapcore.BoolType, zapcore.DurationType, zapcore.TimeType, zapcore.TimeFullType,
		zapcore.Float64Type, zapcore.Float32Type,
		zapcore.Int64Type, zapcore.Int32Type, zapcore.Int16Type, zapcore.Int8Type,
		zapcore.Uint64Type, zapcore.Uint32Type, zapcore.Uint16Type, zapcore.Uint8Type,
		zapcore.SkipType:
		return f
	case zapcore.StringType:
		switch {
		case keyFields[f.Key]:
			return zap.String(f.Key, shortKey(f.String))
		case !textFields[f.Key]:
			return zap.String(f.Key, Hidden)
		case f.Key == "addr" || f.Key == "listen_addr" || f.Key == "metrics_addr":
			return zap.String(f.Key, f.String) // where we listen, or the server we connect to
		case f.Key == "message_id":
			return zap.String(f.Key, messageID(f.String))
		}
		return zap.String(f.Key, Text(f.String))
	case zapcore.ErrorType:
		if err, ok := f.Interface.(error); ok {
			return zap.String(f.Key, Error(err))
		}
	case zapcore.ArrayMarshalerType:
		if textFields[f.Key] {
			return cleanList(f)
		}
	}
	return zap.String(f.Key, Hidden)
}

func cleanList(f zapcore.Field) zapcore.Field {
	enc := zapcore.NewMapObjectEncoder()
	f.AddTo(enc)
	items, _ := enc.Fields[f.Key].([]interface{})
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			return zap.String(f.Key, Hidden)
		}
		out = append(out, Text(s))
	}
	return zap.Strings(f.Key, out)
}

var (
	addressRe   = regexp.MustCompile(`[^\s<>"'(),:;@\[\]=]+@[^\s<>"'(),:;@\[\]/?]+`)
	urlRe       = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	secretRe    = regexp.MustCompile(`(?i)\b(password|passwd|pwd|secret|token|authorization)\s*[=:]\s*(?:(?:basic|bearer|digest|nostr)\s+)?[^\s&]+`)
	bearerRe    = regexp.MustCompile(`(?i)\b(bearer|nostr)\s+[A-Za-z0-9+/_=.-]{16,}`)
	nostrNameRe = regexp.MustCompile(`\b(npub|nsec|note|nevent|nprofile|naddr|ncryptsec)1[a-z0-9]{6,}`)
	longRe      = regexp.MustCompile(`[A-Za-z0-9_+=-]{32,}`)
	ipRe        = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b|(?i)[0-9a-f]{0,4}(?::[0-9a-f]{0,4}){2,8}(?:(?:\.\d{1,3}){3})?`)
	uuidRe      = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	quotedRe    = regexp.MustCompile("\"(?:\\\\.|[^\"\\\\])*\"|(^|[\\s(:])'[^']*'|`[^`]*`")
	ownIDRe     = regexp.MustCompile(`^<?([0-9]{16,}\.[A-Za-z0-9]{8}|[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})@`)
)

// Text removes addresses, secrets and the paths of URLs from s, and shortens
// keys and the text itself.
func Text(s string) string {
	s = urlRe.ReplaceAllStringFunc(s, func(u string) string {
		p, err := url.Parse(u)
		if err != nil || p.Host == "" {
			return u[:strings.Index(u, "://")+3] + Hidden
		}
		return p.Scheme + "://" + p.Host
	})
	s = addressRe.ReplaceAllString(s, "[address]")
	s = secretRe.ReplaceAllString(s, "${1}="+Hidden)
	s = bearerRe.ReplaceAllString(s, "${1} "+Hidden)
	s = nostrNameRe.ReplaceAllStringFunc(s, func(n string) string {
		if strings.HasPrefix(n, "npub1") && len(n) > 12 {
			return n[:12] + "..."
		}
		return n[:strings.Index(n, "1")+1] + Hidden
	})
	s = ipRe.ReplaceAllStringFunc(s, network)
	s = longRe.ReplaceAllStringFunc(s, func(k string) string {
		if uuidRe.MatchString(k) || !strings.ContainsAny(k, "0123456789") {
			return k
		}
		return k[:8] + "..."
	})
	return cut(s)
}

func shortKey(k string) string {
	keep := 8
	if strings.HasPrefix(k, "npub1") {
		keep = 12 // "npub1" says nothing
	} else if strings.HasPrefix(k, "nsec") {
		keep = 0
	}
	if len(k) <= keep {
		return k
	}
	return k[:keep] + "..."
}

// network shortens an internet address to its /24 or /48. Colons of the
// sentence around it may be attached to s.
func network(s string) string {
	for _, colon := range []string{"", ":"} {
		for _, end := range []string{"", ":"} {
			in, ok := strings.CutPrefix(s, colon)
			in, ok2 := strings.CutSuffix(in, end)
			if _, err := netip.ParseAddr(in); ok && ok2 && err == nil {
				return colon + shortNetwork(in) + end
			}
		}
	}
	return s
}

func shortNetwork(s string) string {
	ip, err := netip.ParseAddr(s)
	if err != nil || ip.IsUnspecified() || ip.IsLoopback() {
		return s
	}
	bits := 48
	if ip = ip.Unmap(); ip.Is4() {
		bits = 24
	}
	p, err := ip.Prefix(bits)
	if err != nil {
		return Hidden
	}
	return p.String()
}

func cut(s string) string {
	if len(s) <= maxText {
		return s
	}
	n := maxText
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// Foreign is text that a foreign server, or a person, wrote. It reads as usual
// in an error, and is hidden when that error is logged.
type Foreign string

func (f Foreign) Error() string { return string(f) }

// LogText is what stands in the log instead.
func (f Foreign) LogText() string { return Hidden }

// Opaque keeps err's text but not its type: a caller cannot find the original
// in it, while the log still gets a cleaned version.
func Opaque(err error) error { return opaque{err} }

type opaque struct{ err error }

func (o opaque) Error() string   { return o.err.Error() }
func (o opaque) LogText() string { return Error(o.err) }

// Error is what may be logged of err: no quoted input, no foreign server's
// words, only its code.
func Error(err error) string {
	if err == nil {
		return ""
	}
	return Text(quotedRe.ReplaceAllString(withoutForeign(err), "${1}"+Hidden))
}

// withoutForeign is err's text with the foreign parts in its tree replaced.
func withoutForeign(err error) string {
	switch e := err.(type) { //nolint:errorlint // the tree is walked by hand, node by node
	case interface{ LogText() string }:
		return e.LogText()
	case x509.HostnameError:
		return "the certificate is for another name" // its text lists them all
	case *textproto.Error:
		return fmt.Sprintf("answer %d", e.Code)
	case *pq.Error:
		s := "database error " + string(e.Code)
		if e.Constraint != "" {
			s += " on " + e.Constraint
		}
		return s
	}
	var inner []error
	switch e := err.(type) { //nolint:errorlint // as above
	case interface{ Unwrap() error }:
		inner = []error{e.Unwrap()}
	case interface{ Unwrap() []error }:
		inner = e.Unwrap()
	}
	text := err.Error()
	for _, in := range inner {
		if in == nil || in.Error() == "" {
			continue
		}
		safe := withoutForeign(in)
		if safe == in.Error() {
			continue
		}
		if !strings.Contains(text, in.Error()) {
			// Reworded on the way up: what is foreign in it cannot be told.
			return safe
		}
		text = strings.ReplaceAll(text, in.Error(), safe)
	}
	return text
}

// Domain returns the domain of an address, or "" when it has none.
func Domain(address string) string {
	i := strings.LastIndex(address, "@")
	if i < 0 {
		return ""
	}
	return strings.ToLower(strings.Trim(address[i+1:], "<> "))
}

// messageID keeps an id this service made, without its domain. Any other one
// is its sender's text: a short hash still lets two lines be matched.
func messageID(id string) string {
	if id == "" {
		return ""
	}
	if m := ownIDRe.FindStringSubmatch(id); m != nil {
		return m[1]
	}
	sum := sha256.Sum256([]byte(strings.Trim(id, "<> ")))
	return "other-" + hex.EncodeToString(sum[:4])
}

// StdLog returns a standard-library logger whose lines end up in logger, for
// libraries that only take one.
func StdLog(logger *zap.Logger) *log.Logger { return log.New(stdWriter{logger}, "", 0) }

// TakeOverStdLog sends the standard library's own logger through logger.
func TakeOverStdLog(logger *zap.Logger) {
	log.SetFlags(0)
	log.SetPrefix("")
	log.SetOutput(stdWriter{logger})
}

type stdWriter struct{ logger *zap.Logger }

var goroutineRe = regexp.MustCompile(`(?m)^goroutine \d+ \[`)

func (w stdWriter) Write(p []byte) (int, error) {
	text := strings.TrimSpace(string(p))
	stack := ""
	if at := goroutineRe.FindStringIndex(text); at != nil {
		// net/http reports a panic as its value followed by the stack. The
		// value may be anything; the stack is only program text.
		text, stack = text[:at[0]], text[at[0]:]
	}
	line := Error(errors.New(strings.TrimSpace(text)))
	if stack != "" {
		line = "panic while serving a request"
	}
	w.logger.Error("library: " + line)
	if stack != "" {
		_, _ = fmt.Fprintln(os.Stderr, frames(stack))
	}
	return len(p), nil
}

// frames keeps the file and line of each call, and nothing else.
func frames(stack string) string {
	var out []string
	for _, l := range strings.Split(stack, "\n") {
		if strings.HasPrefix(l, "\t") && strings.Contains(l, ".go:") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
