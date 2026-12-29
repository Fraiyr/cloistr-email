package email

import "testing"

func TestDecodeCharset(t *testing.T) {
	for _, c := range []struct{ name, charset, in, want string }{
		{"windows-1252", "windows-1252", "It\x92s", "It’s"},
		{"case and space", " Windows-1252 ", "caf\xe9", "café"},
		{"latin-1", "ISO-8859-1", "caf\xe9", "café"},
		{"shift-jis", "shift_jis", "\x93\xfa\x96\x7b", "日本"},
		{"utf-8 kept", "utf-8", "café", "café"},
		{"utf-8 labelled ascii", "us-ascii", "café", "café"},
		{"no charset", "", "café", "café"},
		{"unknown charset", "x-made-up", "plain", "plain"},
		{"refused by the web, kept", "iso-2022-kr", "plain", "plain"},
	} {
		if got := string(decodeCharset([]byte(c.in), c.charset)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDecodeHeaderCharsets(t *testing.T) {
	for in, want := range map[string]string{
		"=?windows-1252?Q?It=92s_on?=": "It’s on",
		"=?utf-8?B?Y2Fmw6k=?=":         "café",
		"plain":                        "plain",
	} {
		if got := decodeHeader(in); got != want {
			t.Errorf("decodeHeader(%q) = %q, want %q", in, got, want)
		}
	}
}
