package storage

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// sendLedgerTTL is how long a send id is remembered. A page asks again within
// minutes; a day also covers a laptop that was closed in between.
const sendLedgerTTL = 24 * time.Hour

// sendPending is stored while a send runs, followed by the Unix time it began. It
// is not JSON, so it cannot be mistaken for an answer.
const sendPending = "pending "

// SendLedger remembers which messages were sent, by the id the page gave each,
// so that a repeated request is answered and not sent again. It is in Redis and
// not in the database: it must be quick exactly when the database is slow.
type SendLedger struct{ client redis.UniversalClient }

// SendLedger returns the ledger kept next to the sessions.
func (s *RedisSessionStore) SendLedger() *SendLedger { return &SendLedger{client: s.client} }

// NewSendLedger returns a ledger on client.
func NewSendLedger(client redis.UniversalClient) *SendLedger { return &SendLedger{client: client} }

func sendKey(mailbox, id string) string { return "send:" + mailbox + ":" + id }

// Claim starts a send. When the id is already taken it reports false.
func (l *SendLedger) Claim(ctx context.Context, mailbox, id string) (bool, error) {
	ok, err := l.client.SetNX(ctx, sendKey(mailbox, id), sendPending+strconv.FormatInt(time.Now().Unix(), 10), sendLedgerTTL).Result()
	if err != nil {
		return false, fmt.Errorf("claim send: %w", err)
	}
	return ok, nil
}

// State returns the answer of a finished send, or when one without an answer
// began. Both are empty for an id that was never sent, or whose send failed. A
// server that was stopped never records an answer, so the caller must judge by
// the time whether the send can still be running.
func (l *SendLedger) State(ctx context.Context, mailbox, id string) (answer []byte, began time.Time, err error) {
	v, err := l.client.Get(ctx, sendKey(mailbox, id)).Result()
	if errors.Is(err, redis.Nil) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("send state: %w", err)
	}
	if since, ok := strings.CutPrefix(v, sendPending); ok {
		unix, err := strconv.ParseInt(since, 10, 64)
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("send state: %w", err)
		}
		return nil, time.Unix(unix, 0), nil
	}
	return []byte(v), time.Time{}, nil
}

// Finish records the answer of a message that went out.
func (l *SendLedger) Finish(ctx context.Context, mailbox, id string, answer []byte) error {
	return l.client.Set(ctx, sendKey(mailbox, id), answer, sendLedgerTTL).Err()
}

// Release forgets a send that failed, so that it can be tried again.
func (l *SendLedger) Release(ctx context.Context, mailbox, id string) error {
	return l.client.Del(ctx, sendKey(mailbox, id)).Err()
}
