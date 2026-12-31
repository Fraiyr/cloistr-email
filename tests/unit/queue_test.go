package unit

import (
	"errors"
	"fmt"
	"net/textproto"
	"testing"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/transport"
)

func TestOnlyANotYetIsTriedAgain(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{&textproto.Error{Code: 451, Msg: "greylisted"}, true},
		{errors.New("connection refused"), true},
		{&textproto.Error{Code: 550, Msg: "no such user"}, false},
		{fmt.Errorf("%w: connection lost", transport.ErrNotKnown), false},
	} {
		if got := transport.CanWait(c.err); got != c.want {
			t.Errorf("%v: %v, want %v", c.err, got, c.want)
		}
	}
}
