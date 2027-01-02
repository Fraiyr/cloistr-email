package transport

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func threadHeader(hdr, name string) string {
	for _, line := range strings.Split(hdr, "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), strings.ToLower(name)+":") {
			return strings.TrimSpace(line[len(name)+1:])
		}
	}
	return ""
}

// A reply's threading headers carry each id in exactly one pair of angle
// brackets, however the id was stored. Seen live 2026-12-29: ids stored as
// "<id@host>" went out as "<<id@host>>", which other mail programs do not
// match to the parent.
func TestBuildRawEmail_ThreadingHeadersSingleBrackets(t *testing.T) {
	tr := newTestTransport(t)
	raw, err := tr.buildRawEmail(context.Background(), &Message{
		FromAddress: "alice@cloistr.xyz",
		ToAddresses: []string{"bob@example.com"},
		Subject:     "Re: hi",
		InReplyTo:   "<parent@cloistr.xyz>",
		References:  []string{"<<root@example.com>>", "mid@example.com <parent@cloistr.xyz>", "parent@cloistr.xyz"},
		Body:        "reply",
	})
	if err != nil {
		t.Fatal(err)
	}
	hdr, _ := headerBlock(raw)
	if got := threadHeader(hdr, "In-Reply-To"); got != "<parent@cloistr.xyz>" {
		t.Errorf("In-Reply-To = %q, want <parent@cloistr.xyz>", got)
	}
	want := "<root@example.com> <mid@example.com> <parent@cloistr.xyz>"
	if got := threadHeader(hdr, "References"); got != want {
		t.Errorf("References = %q, want %q", got, want)
	}
	if strings.Contains(hdr, "<<") || strings.Contains(hdr, ">>") {
		t.Errorf("doubled brackets in header block:\n%s", hdr)
	}
}

func TestMessageIDs(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{[]string{"<a@b>"}, []string{"a@b"}},
		{[]string{"<<a@b>>"}, []string{"a@b"}},
		{[]string{"<a@b> <c@d>", "a@b"}, []string{"a@b", "c@d"}},
		{[]string{strings.Repeat("x", 1000) + "@y", "a@b"}, []string{"a@b"}}, // no room on a line
		{[]string{"not-an-id", "@x", "x@", "a@b@c", ""}, nil},
		{[]string{"x@y>\r\nX-Injected: 1\r\n<z"}, []string{"x@y"}},
	}
	for _, c := range cases {
		if got := messageIDs(c.in...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("messageIDs(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
