// Package transport provides email transport mechanisms.
package transport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"go.uber.org/zap"
)

// The outbound queue holds messages for recipients whose mail server asked to
// be tried later. Every message is tried at once when it is sent; only what is
// left over comes here, already signed, for those recipients alone.
//
// A row is erased down to its outcome as soon as nobody is waited for: the text
// goes at once, the row after QueueKept.

const (
	// QueueTries is how long a recipient is tried before Mail gives up.
	QueueTries = 48 * time.Hour
	// QueueKept is how long a finished row says what became of the message.
	QueueKept = 30 * 24 * time.Hour

	// attemptLimit bounds one attempt at one message.
	attemptLimit = 5 * time.Minute
	// attemptLost is when an attempt without a result cannot be running any
	// more: its server was stopped.
	attemptLost = attemptLimit + 5*time.Minute
	// drainTime is how long attempts may go on once the server is stopping.
	drainTime = 10 * time.Second

	queueWorkers = 4
	// perSender is how many of one sender's messages are tried at a time, on all
	// servers together: whoever writes to a slow server waits alone.
	perSender = 2
	queuePoll = 30 * time.Second
)

// retryDelays are the waits after the first, second, ... attempt. The last one
// repeats until QueueTries is over.
var retryDelays = []time.Duration{
	5 * time.Minute, 15 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour,
}

// QueueStatus represents the status of a queued message
type QueueStatus string

const (
	// QueueStatusWaiting is for a next attempt. The version before this
	// one takes "pending" and "retry" rows and sends them another way, so neither
	// is used: during a rollout or after a rollback it leaves these rows alone.
	QueueStatusWaiting QueueStatus = "waiting"

	// QueueStatusProcessing means an attempt is running.
	QueueStatusProcessing QueueStatus = "processing"

	// QueueStatusSent and QueueStatusFailed are over: everybody has it, or
	// somebody in Failed does not.
	QueueStatusSent   QueueStatus = "sent"
	QueueStatusFailed QueueStatus = "failed"

	// QueueStatusHeld means the abuse-control ladder has parked this message.
	// Held messages are never dequeued for delivery until explicitly released,
	// which is what makes the "throttle" and "hold" rungs of the suspend ladder
	// real rather than advisory.
	QueueStatusHeld QueueStatus = "held"
)

// Undelivered is a recipient nobody tries any more, and why in plain words.
type Undelivered struct {
	Address string `json:"address"`
	Why     string `json:"why"`
	// Unknown: it may have arrived.
	Unknown bool `json:"unknown,omitempty"`
}

// QueuedMessage is a message waiting for some of its recipients.
type QueuedMessage struct {
	ID        string
	MessageID string
	From      string
	To        []string // those still waited for
	Raw       []byte   // the complete signed RFC 5322 message
	Status    QueueStatus
	Attempts  int
	CreatedAt time.Time

	QueueMetadata
}

// QueueMetadata is what the metadata column holds.
type QueueMetadata struct {
	SenderPubkey string `json:"sender_pubkey"`
	// Encrypted: never send this without an encrypted connection.
	Encrypted bool          `json:"encrypted,omitempty"`
	Failed    []Undelivered `json:"failed,omitempty"`
	// Told: the sender has the notice about Failed.
	Told bool `json:"told,omitempty"`
}

// OutboundQueue manages the persistent outbound email queue
type OutboundQueue struct {
	db     *sql.DB
	logger *zap.Logger

	onRefused func(ctx context.Context, msg *QueuedMessage, address string, err error)
	onGivenUp func(ctx context.Context, msg *QueuedMessage) error

	poll, drain time.Duration // shorter in tests
}

// NewOutboundQueue creates a new outbound queue
func NewOutboundQueue(db *sql.DB, logger *zap.Logger) *OutboundQueue {
	return &OutboundQueue{db: db, logger: logger, poll: queuePoll, drain: drainTime}
}

// OnRefused sets what is called for each recipient given up on because of their
// mail server's answer or its absence, never for one who may have the message.
func (q *OutboundQueue) OnRefused(f func(ctx context.Context, msg *QueuedMessage, address string, err error)) {
	q.onRefused = f
}

// OnGivenUp sets what tells the sender about msg.Failed, once nobody is waited
// for any more. On an error it is called again later, and two servers may call
// it for the same message, so it must be safe to repeat.
func (q *OutboundQueue) OnGivenUp(f func(ctx context.Context, msg *QueuedMessage) error) {
	q.onGivenUp = f
}

// CanWait reports whether a recipient missed because of err may be tried again
// unasked: not after a final no, and never when the message may have arrived.
func CanWait(err error) bool {
	if err == nil || errors.Is(err, ErrNotKnown) {
		return false
	}
	_, later := Reason(err)
	return later
}

// Enqueue keeps a message that was just tried for the recipients in msg.To.
func (q *OutboundQueue) Enqueue(ctx context.Context, msg *QueuedMessage) error {
	if len(msg.To) == 0 || len(msg.Raw) == 0 || msg.SenderPubkey == "" {
		return errors.New("a queued message needs recipients, its text and its sender")
	}
	if msg.ID == "" {
		msg.ID = uuid.NewString()
	}
	to, err := json.Marshal(msg.To)
	if err != nil {
		return fmt.Errorf("failed to encode recipients: %w", err)
	}
	metadata, err := json.Marshal(msg.QueueMetadata)
	if err != nil {
		return fmt.Errorf("failed to encode metadata: %w", err)
	}
	// When only the answer is lost, the row may be there, and the sender must not
	// be told to send the message again. So this is repeated, for the same row.
	for try := range 3 {
		if try > 0 {
			time.Sleep(time.Second)
		}
		if err = q.insert(ctx, msg, to, metadata); err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("failed to enqueue message: %w", err)
	}
	q.logger.Info("Some recipients will be tried again later",
		zap.String("message_id", msg.MessageID), zap.Int("recipient_count", len(msg.To)))
	return nil
}

func (q *OutboundQueue) insert(ctx context.Context, msg *QueuedMessage, to, metadata []byte) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// Times come from the database alone: the columns have no time zone.
	_, err := q.db.ExecContext(ctx, `
		INSERT INTO outbound_queue (id, message_id, sender, recipients, raw_message, status, attempts, last_attempt, next_attempt, created_at, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, 1, NOW(), NOW() + $7 * INTERVAL '1 second', NOW(), $8)
		ON CONFLICT (id) DO NOTHING`,
		msg.ID, msg.MessageID, msg.From, to, msg.Raw, QueueStatusWaiting, retryDelays[0].Seconds(), metadata)
	return err
}

const queueColumns = `id, message_id, sender, recipients, raw_message, status, attempts, created_at::timestamptz, metadata`

func scanQueued(scan func(...any) error) (*QueuedMessage, error) {
	m := &QueuedMessage{}
	var to, metadata []byte
	if err := scan(&m.ID, &m.MessageID, &m.From, &to, &m.Raw, &m.Status, &m.Attempts, &m.CreatedAt, &metadata); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(to, &m.To); err != nil {
		return nil, fmt.Errorf("recipients of queued message %s: %w", m.ID, err)
	}
	if err := json.Unmarshal(metadata, &m.QueueMetadata); err != nil {
		return nil, fmt.Errorf("metadata of queued message %s: %w", m.ID, err)
	}
	return m, nil
}

// dequeue takes the next message that is due, for one attempt, or returns nil.
// Nothing is sent for a mailbox that is gone.
func (q *OutboundQueue) dequeue(ctx context.Context) (*QueuedMessage, error) {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// One at a time, or two workers would not see each other's choice and go
	// over perSender.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('outbound_queue')::bigint)`); err != nil {
		return nil, err
	}
	m, err := take(ctx, tx, `
		UPDATE outbound_queue SET status = 'processing', last_attempt = NOW(), attempts = attempts + 1
		WHERE id = (
			SELECT id FROM outbound_queue q
			WHERE status = 'waiting' AND next_attempt <= NOW()
			  AND EXISTS (SELECT 1 FROM mailboxes m WHERE m.pubkey = q.metadata->>'sender_pubkey' AND m.deleted_at IS NULL)
			  AND (SELECT COUNT(*) FROM outbound_queue p WHERE p.status = 'processing'
			       AND p.metadata->>'sender_pubkey' = q.metadata->>'sender_pubkey') < $1
			ORDER BY next_attempt LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+queueColumns, perSender)
	if err != nil {
		return nil, err
	}
	return m, tx.Commit()
}

// takeLost takes a message whose attempt was cut off with its server.
func (q *OutboundQueue) takeLost(ctx context.Context) (*QueuedMessage, error) {
	return take(ctx, q.db, `
		UPDATE outbound_queue SET last_attempt = NOW()
		WHERE id = (
			SELECT id FROM outbound_queue
			WHERE status = 'processing' AND last_attempt < NOW() - $1 * INTERVAL '1 second'
			ORDER BY last_attempt LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+queueColumns, attemptLost.Seconds())
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func take(ctx context.Context, db rowQuerier, query string, args ...any) (*QueuedMessage, error) {
	m, err := scanQueued(db.QueryRowContext(ctx, query, args...).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return m, err
}

// finish records an attempt: missed are the recipients who did not get the
// message. Those who may be tried again stay; when there are none, the text is
// erased.
func (q *OutboundQueue) finish(ctx context.Context, m *QueuedMessage, missed []NotDelivered) error {
	age := time.Since(m.CreatedAt)
	waiting := []string{}
	var over []NotDelivered
	for _, r := range missed {
		if CanWait(r.Err) && age < QueueTries {
			waiting = append(waiting, r.Address)
			continue
		}
		over = append(over, r)
		why, _ := Reason(r.Err)
		if CanWait(r.Err) {
			why += ", for two days"
		}
		m.Failed = append(m.Failed, Undelivered{Address: r.Address, Why: why, Unknown: errors.Is(r.Err, ErrNotKnown)})
	}

	m.To, m.Status = waiting, QueueStatusWaiting
	if len(waiting) == 0 {
		m.Raw, m.Status = []byte{}, QueueStatusSent
		if len(m.Failed) > 0 {
			m.Status = QueueStatusFailed
		}
	}
	// The last attempt is made when the two days are over, not hours before.
	delay := min(retryDelays[min(max(m.Attempts, 1), len(retryDelays))-1], max(QueueTries-age, 0))

	to, err := json.Marshal(waiting)
	if err != nil {
		return fmt.Errorf("failed to encode recipients: %w", err)
	}
	metadata, err := json.Marshal(m.QueueMetadata)
	if err != nil {
		return fmt.Errorf("failed to encode metadata: %w", err)
	}
	if _, err := q.db.ExecContext(ctx, `
		UPDATE outbound_queue
		SET status = CASE WHEN $2::text = 'waiting' AND metadata->'hold' IS NOT NULL THEN 'held' ELSE $2::text END, recipients = $3, metadata = $4, next_attempt = NOW() + $5 * INTERVAL '1 second',
		    raw_message = CASE WHEN $2::text = 'waiting' THEN raw_message ELSE ''::bytea END
		WHERE id = $1 AND status = 'processing'`,
		m.ID, m.Status, to, metadata, delay.Seconds()); err != nil {
		return fmt.Errorf("failed to record an attempt: %w", err)
	}
	q.logger.Info("Tried a waiting message again",
		zap.String("message_id", m.MessageID), zap.Int("attempt", m.Attempts),
		zap.Int("still_waiting", len(waiting)), zap.Int("given_up", len(over)))

	if q.onRefused != nil {
		for _, r := range over {
			if !errors.Is(r.Err, ErrNotKnown) && !errors.Is(r.Err, ErrSenderSuspended) && !errors.Is(r.Err, ErrNotTried) {
				q.onRefused(ctx, m, r.Address, r.Err)
			}
		}
	}
	return nil
}

// Waiting is what a Sent message shows about its recipients.
type Waiting struct {
	// Address is still being tried, until Until, if Failed is nil.
	Address string
	Until   time.Time
	Failed  *Undelivered
}

// StateOf returns, by Message-ID, who has not got the sender's own messages.
func (q *OutboundQueue) StateOf(ctx context.Context, senderPubkey string, messageIDs []string) (map[string][]Waiting, error) {
	if len(messageIDs) == 0 {
		return nil, nil
	}
	rows, err := q.db.QueryContext(ctx, `
		SELECT id, message_id, sender, recipients, ''::bytea, status, attempts, created_at::timestamptz, metadata
		FROM outbound_queue
		WHERE message_id = ANY($1) AND metadata->>'sender_pubkey' = $2 AND status <> 'sent'`,
		pq.Array(messageIDs), senderPubkey)
	if err != nil {
		return nil, fmt.Errorf("failed to read queued messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]Waiting{}
	for rows.Next() {
		m, err := scanQueued(rows.Scan)
		if err != nil {
			return nil, err
		}
		for _, a := range m.To {
			out[m.MessageID] = append(out[m.MessageID], Waiting{Address: a, Until: m.CreatedAt.Add(QueueTries)})
		}
		for _, f := range m.Failed {
			out[m.MessageID] = append(out[m.MessageID], Waiting{Address: f.Address, Failed: &f})
		}
	}
	return out, rows.Err()
}

// tellSenders gives the notice for every message that is over and has not
// reached everybody.
func (q *OutboundQueue) tellSenders(ctx context.Context) error {
	if q.onGivenUp == nil {
		return nil
	}
	rows, err := q.db.QueryContext(ctx, `
		SELECT `+queueColumns+` FROM outbound_queue
		WHERE status = 'failed' AND metadata->'told' IS NULL
		ORDER BY last_attempt LIMIT 50`)
	if err != nil {
		return fmt.Errorf("failed to read messages given up on: %w", err)
	}
	var over []*QueuedMessage
	for rows.Next() {
		m, err := scanQueued(rows.Scan)
		if err != nil {
			_ = rows.Close()
			return err
		}
		over = append(over, m)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return fmt.Errorf("failed to read messages given up on: %w", err)
	}
	for _, m := range over {
		if err := q.onGivenUp(ctx, m); err != nil {
			q.logger.Error("The sender was not told that a message did not arrive; trying again",
				zap.String("message_id", m.MessageID), zap.Error(err))
			continue
		}
		if _, err := q.db.ExecContext(ctx, `
			UPDATE outbound_queue SET metadata = metadata || '{"told": true}' WHERE id = $1`, m.ID); err != nil {
			return fmt.Errorf("failed to record a notice: %w", err)
		}
	}
	return nil
}

// Purge removes rows whose time is over, and everything of mailboxes that are
// gone.
func (q *OutboundQueue) Purge(ctx context.Context) (int64, error) {
	res, err := q.db.ExecContext(ctx, `
		DELETE FROM outbound_queue q
		WHERE (status IN ('sent', 'failed') AND created_at < NOW() - $1 * INTERVAL '1 second')
		   OR NOT EXISTS (SELECT 1 FROM mailboxes m WHERE m.pubkey = q.metadata->>'sender_pubkey' AND m.deleted_at IS NULL)`,
		QueueKept.Seconds())
	if err != nil {
		return 0, fmt.Errorf("failed to purge the queue: %w", err)
	}
	return res.RowsAffected()
}

// HoldForSender parks every not-yet-delivered message from a sender. Used by
// the suspend ladder's hold rung: mail already accepted is retained (not
// bounced) so a false positive can be undone by ReleaseForSender.
// A message being tried at this moment is held when that attempt is over.
// Returns the number of messages held.
func (q *OutboundQueue) HoldForSender(ctx context.Context, senderPubkey string) (int64, error) {
	res, err := q.db.ExecContext(ctx, `
		UPDATE outbound_queue
		SET status = CASE WHEN status = 'processing' THEN status ELSE 'held' END,
		    metadata = CASE WHEN status = 'processing' THEN metadata || '{"hold": true}' ELSE metadata END
		WHERE metadata->>'sender_pubkey' = $1
		  AND status IN ('waiting', 'processing')
	`, senderPubkey)
	if err != nil {
		return 0, fmt.Errorf("failed to hold messages for sender: %w", err)
	}
	n, _ := res.RowsAffected()
	q.logger.Info("Held queued messages for sender",
		zap.String("sender_pubkey", senderPubkey), zap.Int64("held", n))
	return n, nil
}

// ReleaseForSender returns held messages to the waiting ones for delivery,
// scheduling them immediately. The inverse of HoldForSender.
func (q *OutboundQueue) ReleaseForSender(ctx context.Context, senderPubkey string) (int64, error) {
	res, err := q.db.ExecContext(ctx, `
		UPDATE outbound_queue
		SET status = CASE WHEN status = 'held' THEN 'waiting' ELSE status END,
		    next_attempt = NOW(), metadata = metadata - 'hold'
		WHERE metadata->>'sender_pubkey' = $1
		  AND (status = 'held' OR status = 'processing' AND metadata->'hold' IS NOT NULL)
	`, senderPubkey)
	if err != nil {
		return 0, fmt.Errorf("failed to release messages for sender: %w", err)
	}
	n, _ := res.RowsAffected()
	q.logger.Info("Released held messages for sender",
		zap.String("sender_pubkey", senderPubkey), zap.Int64("released", n))
	return n, nil
}

// DeliverFunc makes one attempt and returns who did not get the message.
type DeliverFunc func(ctx context.Context, msg *QueuedMessage) []NotDelivered

// Run tries waiting messages until ctx is cancelled, and returns when no
// attempt is running any more. Attempts under way then have a moment to end;
// after it their connections are closed, so that each still has a definite
// result: not taken, or not known.
func (q *OutboundQueue) Run(ctx context.Context, deliver DeliverFunc) {
	attempts, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(q.drain, stop) })()

	var wg sync.WaitGroup
	every := func(work func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(q.poll)
			defer ticker.Stop()
			for {
				if err := work(); err != nil && ctx.Err() == nil {
					q.logger.Error("Outbound queue", zap.Error(err))
				}
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
	for range queueWorkers {
		every(func() error {
			for ctx.Err() == nil {
				m, err := q.dequeue(ctx)
				if err != nil || m == nil {
					return err
				}
				attempt, cancel := context.WithTimeout(attempts, attemptLimit)
				missed := deliver(attempt, m)
				cancel()
				q.record(ctx, m, missed)
			}
			return nil
		})
	}
	every(func() error {
		for ctx.Err() == nil {
			m, err := q.takeLost(ctx)
			if err != nil {
				return err
			}
			if m == nil {
				break
			}
			q.record(ctx, m, notDelivered(m.To, ErrNotKnown))
		}
		_, err := q.Purge(ctx)
		return errors.Join(err, q.tellSenders(ctx))
	})
	wg.Wait()
}

// record is finish, also while the server is stopping, and more than once: a
// result that is lost has to be told as "it may have arrived".
func (q *OutboundQueue) record(ctx context.Context, m *QueuedMessage, missed []NotDelivered) {
	before, failed := *m, slices.Clone(m.Failed)
	for try := range 3 {
		time.Sleep(time.Duration(try) * time.Second)
		*m = before
		m.Failed = slices.Clone(failed)
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := q.finish(dbCtx, m, missed)
		cancel()
		if err == nil {
			return
		}
		q.logger.Error("Failed to record an attempt", zap.String("message_id", m.MessageID), zap.Error(err))
	}
}
