package storage

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// SendLogKept is how long a send is remembered. Mail servers give up after
// about five days, so a late bounce still finds its sender.
const SendLogKept = 14 * 24 * time.Hour

// RecordSend notes that a message was handed to other mail servers: who sent
// it, to how many, and how many of them were refused. Never to whom or what.
func (p *PostgreSQL) RecordSend(ctx context.Context, senderPubkey, messageID string, recipients, refused int) error {
	_, err := p.db.ExecContext(ctx, `
		INSERT INTO send_log (sender_pubkey, message_id, recipients, refused)
		VALUES ($1, $2, $3, $4)`, senderPubkey, strings.Trim(messageID, "<> "), recipients, refused)
	if err != nil {
		return fmt.Errorf("record send: %w", err)
	}
	return nil
}

// PurgeSendLog removes sends older than SendLogKept.
func (p *PostgreSQL) PurgeSendLog(ctx context.Context) (int64, error) {
	res, err := p.db.ExecContext(ctx, `DELETE FROM send_log WHERE sent_at < $1`, time.Now().Add(-SendLogKept))
	if err != nil {
		return 0, fmt.Errorf("purge send log: %w", err)
	}
	return res.RowsAffected()
}
