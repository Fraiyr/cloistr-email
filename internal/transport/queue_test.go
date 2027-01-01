package transport

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"go.uber.org/zap"

	"git.aegis-hq.xyz/coldforge/cloistr-email/internal/testdb"
)

const queueUser = "aa11"

// queueBench is a queue on a real database, sending to small real servers.
type queueBench struct {
	*testing.T
	*OutboundQueue
	db *sql.DB
	tr *SMTPTransport

	mu      sync.Mutex
	servers map[string]*fakeMX
	refused []string
	told    []QueuedMessage
	tellErr error
}

func newQueueBench(t *testing.T) *queueBench {
	t.Helper()
	db, err := sql.Open("postgres", testdb.Empty(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	table, err := os.ReadFile("../../configs/migrations/003_outbound_queue.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(table) + `; CREATE TABLE mailboxes (pubkey TEXT, deleted_at TIMESTAMPTZ); INSERT INTO mailboxes VALUES ('` + queueUser + `')`); err != nil {
		t.Fatal(err)
	}
	b := &queueBench{T: t, OutboundQueue: NewOutboundQueue(db, zap.NewNop()), db: db, servers: map[string]*fakeMX{}}
	b.poll, b.drain = 20*time.Millisecond, 100*time.Millisecond
	b.OnRefused(func(_ context.Context, _ *QueuedMessage, address string, _ error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.refused = append(b.refused, address)
	})
	b.OnGivenUp(func(_ context.Context, m *QueuedMessage) error {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.told = append(b.told, *m)
		err := b.tellErr
		b.tellErr = nil
		return err
	})
	if b.tr, err = NewSMTPTransport(&SMTPConfig{DeliveryMode: DeliveryModeDirect, Timeout: time.Second}, nil, zap.NewNop()); err != nil {
		t.Fatal(err)
	}
	b.tr.resolveMX = func(_ context.Context, domain string) ([]string, error) {
		b.mu.Lock()
		defer b.mu.Unlock()
		return []string{b.servers[domain].addr}, nil
	}
	b.tr.tlsPolicy = func(context.Context, string) *stsPolicy { return nil }
	b.tr.toHost = func(ctx context.Context, addr string, rule hostRule, from string, to []string, m []byte) error {
		rule.ours = true // they are on this machine
		return b.tr.sendToHost(ctx, strings.TrimSuffix(addr, ":25"), rule, from, to, m)
	}
	return b
}

func (b *queueBench) server(domain, how string) *fakeMX {
	f := newFakeMX(b.T, how)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.servers[domain] = f
	return f
}

// put queues a message that is due now.
func (b *queueBench) put(to ...string) *QueuedMessage {
	b.Helper()
	m := &QueuedMessage{MessageID: "m1@cloistr.xyz", From: "me@cloistr.xyz", To: to, Raw: []byte("Subject: x\r\n\r\nsecret"), QueueMetadata: QueueMetadata{SenderPubkey: queueUser}}
	if err := b.Enqueue(b.Context(), m); err != nil {
		b.Fatal(err)
	}
	b.set("next_attempt = NOW()")
	return m
}

func (b *queueBench) set(what string) {
	b.Helper()
	if _, err := b.db.Exec("UPDATE outbound_queue SET " + what); err != nil {
		b.Fatal(err)
	}
}

// run lets the queue work until done, and for a moment longer.
func (b *queueBench) run(done func() bool) {
	b.Helper()
	ctx, stop := context.WithCancel(b.Context())
	over := make(chan struct{})
	go func() { defer close(over); b.OutboundQueue.Run(ctx, b.tr.SendQueued) }()
	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			b.Error("it never happened")
			break
		}
	}
	time.Sleep(100 * time.Millisecond)
	stop()
	<-over
}

// row is "status to raw-length".
func (b *queueBench) row() string {
	b.Helper()
	var s string
	if err := b.db.QueryRow(`SELECT status || ' ' || recipients::text || ' ' || length(raw_message) FROM outbound_queue`).Scan(&s); err != nil {
		b.Fatal(err)
	}
	return s
}

func (b *queueBench) rowIs(want string) func() bool { return func() bool { return b.row() == want } }

func (b *queueBench) notices() []QueuedMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.told)
}

// Only who has not got it is tried again, and the text goes when all have it.
func TestQueueTriesOnlyWhoHasNotGotIt(t *testing.T) {
	b := newQueueBench(t)
	b.server("a.test", "later")
	ok := b.server("b.test", "ok")
	b.put(bob, "eve@b.test")
	b.run(b.rowIs(`waiting ["bob@a.test"] 20`))
	if ok.has() != "eve@b.test" {
		t.Fatalf("b.test has it for %q", ok.has())
	}

	a := b.server("a.test", "ok")
	b.set("next_attempt = NOW()")
	b.run(b.rowIs("sent [] 0"))
	if a.has() != bob || ok.has() != "eve@b.test" {
		t.Errorf("a has %q, b has %q", a.has(), ok.has())
	}
	if n := b.notices(); len(n) != 0 {
		t.Errorf("a notice about a delivered message: %+v", n)
	}
}

// One notice for the whole message, when nobody is waited for any more, and
// again only if it could not be given.
func TestQueueGivesUpWithOneNotice(t *testing.T) {
	b := newQueueBench(t)
	b.server("a.test", "later")
	b.server("b.test", "no")
	b.put(bob, "eve@b.test")
	b.run(b.rowIs(`waiting ["bob@a.test"] 20`))
	if n := b.notices(); len(n) != 0 {
		t.Fatalf("a notice while bob is still tried: %+v", n)
	}
	state, err := b.StateOf(t.Context(), queueUser, []string{"m1@cloistr.xyz", "other"})
	if w := state["m1@cloistr.xyz"]; err != nil || len(w) != 2 || w[0].Address != bob || w[0].Failed != nil || time.Until(w[0].Until).Round(time.Hour) != QueueTries ||
		w[1].Address != "eve@b.test" || !strings.Contains(w[1].Failed.Why, "Spam") {
		t.Errorf("state %+v %v", state, err)
	}
	if state, _ := b.StateOf(t.Context(), "somebody else", []string{"m1@cloistr.xyz"}); len(state) != 0 {
		t.Errorf("shown to somebody else: %+v", state)
	}

	b.tellErr = errors.New("no database")
	b.set("next_attempt = NOW(), created_at = NOW() - INTERVAL '48 hours'")
	b.run(func() bool { return len(b.notices()) == 2 })
	if got := b.row(); got != "failed [] 0" {
		t.Errorf("row %s", got)
	}
	n := b.notices()
	if len(n) != 2 || len(n[1].Failed) != 2 {
		t.Fatalf("notices %+v", n)
	}
	if f := n[1].Failed; f[0].Address != "eve@b.test" || f[1] != (Undelivered{Address: bob, Why: "their mail server asked us to try again later, for two days"}) {
		t.Errorf("%+v", f)
	}
	if slices.Sort(b.refused); !slices.Equal(b.refused, []string{bob, "eve@b.test"}) {
		t.Errorf("recorded as refused: %v", b.refused)
	}
}

// Whoever may have it is never tried again.
func TestQueueNeverRepeatsWhatMayHaveArrived(t *testing.T) {
	b := newQueueBench(t)
	a := b.server("a.test", "drop")
	b.put(bob)
	b.run(func() bool { return len(b.notices()) == 1 })
	b.set("next_attempt = NOW()")
	b.run(func() bool { return true })
	if a.has() != bob || b.row() != "failed [] 0" {
		t.Errorf("a has %q, row %s", a.has(), b.row())
	}
	if n := b.notices(); len(n) != 1 || !n[0].Failed[0].Unknown || len(b.refused) != 0 {
		t.Errorf("notices %+v, refused %v", n, b.refused)
	}
}

// An attempt that ended with its server: not known. One that may be running is
// left alone.
func TestQueueAfterItsServerWasKilled(t *testing.T) {
	b := newQueueBench(t)
	a := b.server("a.test", "ok")
	b.put(bob)
	b.set("status = 'processing', last_attempt = NOW() - INTERVAL '6 minutes'")
	b.run(func() bool { return true })
	if got := b.row(); got != `processing ["bob@a.test"] 20` {
		t.Fatalf("a running attempt was touched: %s", got)
	}
	b.set("last_attempt = NOW() - INTERVAL '11 minutes'")
	b.run(func() bool { return len(b.notices()) == 1 })
	if a.has() != "" || !b.notices()[0].Failed[0].Unknown {
		t.Errorf("a has %q, %+v", a.has(), b.notices())
	}
}

// A release ends attempts early, and each still has a definite result.
func TestQueueStopsWithAResult(t *testing.T) {
	for how, want := range map[string]string{"silent": `waiting ["bob@a.test"] 20`, "mute": "failed [] 0"} {
		b := newQueueBench(t)
		b.server("a.test", how)
		b.put(bob)
		began := time.Now()
		b.run(func() bool { return strings.HasPrefix(b.row(), "processing") })
		if took := time.Since(began); took > 3*time.Second {
			t.Errorf("%s: stopping took %s", how, took)
		}
		if got := b.row(); got != want {
			t.Errorf("%s: %s, want %s", how, got, want)
		}
	}
}

func TestTwoQueuesSendOnce(t *testing.T) {
	b := newQueueBench(t)
	a := b.server("a.test", "ok")
	var want []string
	for i := range 30 {
		to := fmt.Sprintf("u%02d@a.test", i)
		want = append(want, to)
		b.put(to)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go b.OutboundQueue.Run(ctx, b.tr.SendQueued)
	b.run(func() bool { return strings.Count(a.has(), "@") >= len(want) })
	got := strings.Fields(a.has())
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("got %v", got)
	}
}

// What the sender chose to encrypt does not go out in the clear later either.
func TestQueueKeepsTheEncryptionPromise(t *testing.T) {
	b := newQueueBench(t)
	a := b.server("a.test", "broken")
	b.put(bob)
	b.set(`metadata = metadata || '{"encrypted": true}'`)
	b.run(func() bool { return strings.HasPrefix(b.row(), "waiting") && b.attempts() == 2 })
	if a.has() != "" {
		t.Fatal("sent without encryption")
	}
	b.set(`next_attempt = NOW(), metadata = metadata - 'encrypted'`)
	b.run(b.rowIs("sent [] 0"))
	if a.has() != bob {
		t.Errorf("an ordinary message does not go out: %q", a.has())
	}
}

func (b *queueBench) attempts() (n int) {
	b.Helper()
	if err := b.db.QueryRow("SELECT attempts FROM outbound_queue").Scan(&n); err != nil {
		b.Fatal(err)
	}
	return n
}

// 5 minutes, then ever longer, and a last time when the two days are over.
func TestQueueWaitsLongerEachTime(t *testing.T) {
	b := newQueueBench(t)
	b.put(bob)
	b.set("next_attempt = NOW() - INTERVAL '1 second'")
	for _, c := range []struct {
		attempts int
		age      time.Duration
		want     time.Duration
	}{
		{1, 0, 15 * time.Minute},
		{2, time.Hour, time.Hour},
		{5, 10 * time.Hour, 8 * time.Hour},
		{9, 20 * time.Hour, 8 * time.Hour},
		{10, 47 * time.Hour, time.Hour},
	} {
		b.set(fmt.Sprintf("status = 'waiting', next_attempt = NOW(), attempts = %d, created_at = NOW() - %d * INTERVAL '1 second'", c.attempts, int(c.age.Seconds())))
		m, err := b.dequeue(t.Context())
		if err != nil || m == nil {
			t.Fatal(m, err)
		}
		if err := b.finish(t.Context(), m, notDelivered(m.To, errors.New("connection refused"))); err != nil {
			t.Fatal(err)
		}
		var wait float64
		if err := b.db.QueryRow("SELECT EXTRACT(EPOCH FROM next_attempt - NOW()) FROM outbound_queue").Scan(&wait); err != nil {
			t.Fatal(err)
		}
		if got := time.Duration(wait * float64(time.Second)).Round(time.Minute); got != c.want {
			t.Errorf("after attempt %d at %s: %s, want %s", c.attempts+1, c.age, got, c.want)
		}
	}
}

func TestQueueForgets(t *testing.T) {
	b := newQueueBench(t)
	a := b.server("a.test", "ok")
	left := func() (n int) {
		if err := b.db.QueryRow("SELECT COUNT(*) FROM outbound_queue").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	b.put(bob)
	b.set("status = 'sent', created_at = NOW() - INTERVAL '29 days'")
	if _, err := b.Purge(t.Context()); err != nil || left() != 1 {
		t.Fatalf("%d left, %v", left(), err)
	}
	b.set("created_at = NOW() - INTERVAL '31 days'")
	if _, err := b.Purge(t.Context()); err != nil || left() != 0 {
		t.Fatalf("%d left, %v", left(), err)
	}

	// A deleted mailbox sends nothing more, and its text goes.
	b.put(bob)
	if _, err := b.db.Exec("UPDATE mailboxes SET deleted_at = NOW()"); err != nil {
		t.Fatal(err)
	}
	b.run(func() bool { return left() == 0 })
	if a.has() != "" {
		t.Error("sent for a deleted mailbox")
	}
}

// A hold that comes while a message is being tried takes effect after it.
func TestQueueHoldsWhatIsBeingTried(t *testing.T) {
	b := newQueueBench(t)
	for _, release := range []bool{false, true} {
		b.put(bob)
		m, err := b.dequeue(t.Context())
		if err != nil || m == nil {
			t.Fatal(m, err)
		}
		if n, err := b.HoldForSender(t.Context(), queueUser); n != 1 || err != nil {
			t.Fatal(n, err)
		}
		want := "held"
		if release {
			want = "waiting"
			if n, err := b.ReleaseForSender(t.Context(), queueUser); n != 1 || err != nil {
				t.Fatal(n, err)
			}
		}
		if err := b.finish(t.Context(), m, notDelivered(m.To, errors.New("connection refused"))); err != nil {
			t.Fatal(err)
		}
		if got := b.row(); got != want+` ["bob@a.test"] 20` {
			t.Errorf("released %v: %s", release, got)
		}
		if _, err := b.db.Exec("DELETE FROM outbound_queue"); err != nil {
			t.Fatal(err)
		}
	}
}

// Somebody writing to silent servers does not hold up the others.
func TestQueueLeavesRoomForOthers(t *testing.T) {
	b := newQueueBench(t)
	b.server("a.test", "silent")
	for range 3 * queueWorkers {
		b.put(bob)
	}
	if _, err := b.db.Exec("INSERT INTO mailboxes VALUES ('bb22')"); err != nil {
		t.Fatal(err)
	}
	other := b.server("b.test", "ok")
	m := &QueuedMessage{MessageID: "m2@cloistr.xyz", From: "you@cloistr.xyz", To: []string{"eve@b.test"}, Raw: []byte("x"), QueueMetadata: QueueMetadata{SenderPubkey: "bb22"}}
	if err := b.Enqueue(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	b.set("next_attempt = CASE WHEN message_id = 'm2@cloistr.xyz' THEN NOW() ELSE NOW() - INTERVAL '1 hour' END")
	busy := 0
	b.run(func() bool {
		var n int
		if err := b.db.QueryRow("SELECT COUNT(*) FROM outbound_queue WHERE status = 'processing' AND message_id = 'm1@cloistr.xyz'").Scan(&n); err != nil {
			t.Error(err)
		}
		busy = max(busy, n)
		return other.has() != "" && busy >= perSender
	})
	if busy != perSender {
		t.Errorf("%d attempts at a time for one sender", busy)
	}
}

// Also when many workers choose at the same moment.
func TestQueueLimitHoldsInARace(t *testing.T) {
	b := newQueueBench(t)
	for range 3 * queueWorkers {
		b.put(bob)
	}
	for round := range 20 {
		b.set("status = 'waiting', next_attempt = NOW()")
		var wg sync.WaitGroup
		var taken atomic.Int32
		start := make(chan struct{})
		for range 2 * queueWorkers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if m, err := b.dequeue(t.Context()); err != nil {
					t.Error(err)
				} else if m != nil {
					taken.Add(1)
				}
			}()
		}
		close(start)
		if wg.Wait(); taken.Load() != perSender {
			t.Fatalf("round %d: %d at a time", round, taken.Load())
		}
	}
}

// The row was written but the answer lost: still one row, and no error.
func TestEnqueueSurvivesALostAnswer(t *testing.T) {
	b := newQueueBench(t)
	if err := b.Enqueue(t.Context(), b.put(bob)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := b.db.QueryRow("SELECT COUNT(*) FROM outbound_queue").Scan(&n); err != nil || n != 1 {
		t.Errorf("%d rows, %v", n, err)
	}

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectExec("INSERT INTO outbound_queue").WillReturnError(errors.New("connection lost"))
	mock.ExpectExec("INSERT INTO outbound_queue").WillReturnResult(sqlmock.NewResult(0, 0))
	m := &QueuedMessage{To: []string{bob}, Raw: []byte("x"), QueueMetadata: QueueMetadata{SenderPubkey: queueUser}}
	if err := NewOutboundQueue(db, zap.NewNop()).Enqueue(t.Context(), m); err != nil {
		t.Errorf("the sender would be told to send it again: %v", err)
	}
}

func TestQueueHoldsAndReleases(t *testing.T) {
	b := newQueueBench(t)
	a := b.server("a.test", "ok")
	b.put(bob)
	if n, err := b.HoldForSender(t.Context(), queueUser); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	b.run(func() bool { return true })
	if a.has() != "" {
		t.Fatal("sent while held")
	}
	if n, err := b.ReleaseForSender(t.Context(), queueUser); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	b.run(b.rowIs("sent [] 0"))
}
