package storage

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// Needs a Redis at TEST_REDIS_URL. In CI it must run, not skip.
func TestSendLedger(t *testing.T) {
	url := os.Getenv("TEST_REDIS_URL")
	if url == "" {
		if os.Getenv("CI") == "true" {
			t.Fatal("TEST_REDIS_URL is not set (CI=true: this test must run here, not skip)")
		}
		t.Skip("TEST_REDIS_URL is not set")
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal("TEST_REDIS_URL is not a Redis URL")
	}
	client := redis.NewClient(opt)
	t.Cleanup(func() { _ = client.Close() })
	l, ctx := NewSendLedger(client), context.Background()
	id := uuid.NewString()

	// Many at once: one may send.
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := l.Claim(ctx, "alice", id)
			if err != nil {
				t.Error(err)
			}
			if ok {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d claims won, want 1", won.Load())
	}
	check := func(what, mailbox string, wantAnswer string, wantPending bool) {
		t.Helper()
		answer, began, err := l.State(ctx, mailbox, id)
		if err != nil || string(answer) != wantAnswer || began.IsZero() == wantPending {
			t.Errorf("%s: answer %q began %v err %v", what, answer, began, err)
		}
		if wantPending && time.Since(began).Abs() > 5*time.Second {
			t.Errorf("%s: began %v, want just now", what, began)
		}
	}
	check("while it runs", "alice", "", true)
	check("another mailbox, same id", "bob", "", false)
	if ok, _ := l.Claim(ctx, "bob", id); !ok {
		t.Error("another mailbox cannot use the same id")
	}
	if err := l.Finish(ctx, "alice", id, []byte(`{"status":"sent"}`)); err != nil {
		t.Fatal(err)
	}
	check("finished", "alice", `{"status":"sent"}`, false)
	if ok, _ := l.Claim(ctx, "alice", id); ok {
		t.Error("a sent message could be claimed again")
	}
	if ttl := client.TTL(ctx, sendKey("alice", id)).Val(); ttl <= 0 || ttl > sendLedgerTTL {
		t.Errorf("remembered for %v", ttl)
	}
	if err := l.Release(ctx, "bob", id); err != nil {
		t.Fatal(err)
	}
	check("released", "bob", "", false)
	if ok, _ := l.Claim(ctx, "bob", id); !ok {
		t.Error("a failed send cannot be tried again")
	}
}
