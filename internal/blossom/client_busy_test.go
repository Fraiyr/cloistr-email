package blossom

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nbd-wtf/go-nostr"
	"go.uber.org/zap"
)

// busyServer answers with the given codes, then takes the file.
func busyServer(t *testing.T, retryAfter string, codes ...int) (Server, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(asked.Add(1))
		if n > len(codes) {
			w.WriteHeader(http.StatusCreated)
			return
		}
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(codes[n-1])
	}))
	t.Cleanup(s.Close)
	return Server{URL: s.URL}, &asked
}

func uploadWithin(t *testing.T, limit time.Duration, servers ...Server) (time.Duration, error) {
	t.Helper()
	signer, err := NewLocalAuthSigner(nostr.GeneratePrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	began := time.Now()
	_, err = NewClient(signer, zap.NewNop()).Upload(ctx, []byte("x"), "", servers, 1)
	return time.Since(began), err
}

func TestUploadWaitsForABusyServer(t *testing.T) {
	for name, tc := range map[string]struct {
		retryAfter string
		codes      []int
		limit      time.Duration
		asked      int32
		ok         bool
		atLeast    time.Duration
	}{
		"waits as long as asked":             {"2", []int{503}, 30 * time.Second, 2, true, 2 * time.Second},
		"429 without a time":                 {"", []int{429}, 30 * time.Second, 2, true, time.Second},
		"gives up after three tries":         {"1", []int{503, 503, 503, 503}, 30 * time.Second, 3, false, 2 * time.Second},
		"too long a wait: answers at once":   {"3600", []int{503}, time.Hour * 3, 1, false, 0},
		"no time left for it: same":          {"2", []int{503}, 3 * time.Second, 1, false, 0},
		"another error is not about waiting": {"1", []int{500}, 30 * time.Second, 1, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, asked := busyServer(t, tc.retryAfter, tc.codes...)
			took, err := uploadWithin(t, tc.limit, server)
			if (err == nil) != tc.ok || asked.Load() != tc.asked {
				t.Errorf("err %v after %d tries, want success=%v after %d", err, asked.Load(), tc.ok, tc.asked)
			}
			var status *StatusError
			if err != nil && !errors.As(err, &status) {
				t.Errorf("the error does not say what the server answered: %v", err)
			}
			if took < tc.atLeast || tc.atLeast == 0 && took > time.Second {
				t.Errorf("took %v, want at least %v", took, tc.atLeast)
			}
		})
	}
}

func TestUploadAsksTheNextServerBeforeWaiting(t *testing.T) {
	busy, _ := busyServer(t, "5", 503, 503, 503)
	well, _ := busyServer(t, "")
	well.Priority = 1
	if took, err := uploadWithin(t, 30*time.Second, busy, well); err != nil || took > time.Second {
		t.Errorf("took %v: %v", took, err)
	}
}

func TestRetryAfterDate(t *testing.T) {
	if got := retryAfter(time.Now().Add(time.Minute).UTC().Format(http.TimeFormat)); got < 55*time.Second || got > time.Minute {
		t.Errorf("a date one minute ahead gives %v", got)
	}
	for _, bad := range []string{"", "soon", "-5", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)} {
		if got := retryAfter(bad); got != 0 {
			t.Errorf("%q gives %v, want 0", bad, got)
		}
	}
}
