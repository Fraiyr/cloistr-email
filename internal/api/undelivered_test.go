package api

import (
	"net/textproto"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

func TestUndeliveredText(t *testing.T) {
	later := transport.NotDelivered{Address: "a@x.test", Err: &textproto.Error{Code: 451, Msg: "greylisted"}}
	never := transport.NotDelivered{Address: "b@y.test", Err: &textproto.Error{Code: 550, Msg: "No such user."}}
	for _, c := range []struct {
		who  []transport.NotDelivered
		want string
	}{
		{[]transport.NotDelivered{later}, "Your message was not sent. a@x.test: their mail server asked us to try again later. Try again in about 15 minutes."},
		{[]transport.NotDelivered{never}, "Your message was not sent. b@y.test: their mail server refused it: No such user."},
	} {
		if got := undeliveredText(&transport.DeliveryError{Recipients: c.who}); got != c.want {
			t.Errorf("got  %q\nwant %q", got, c.want)
		}
	}
}
