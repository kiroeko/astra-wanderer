package chat

import (
	"context"
	"errors"
)

func (s Repository) PrunePresence(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_channel_presence WHERE presence_id IN (
		SELECT presence_id FROM chat_channel_presence WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}

func (s Repository) PruneDeliveries(ctx context.Context) error {
	_, messages := s.db.ExecContext(ctx, `DELETE FROM chat_live_deliveries WHERE (scope, channel_key, sequence) IN (
		SELECT scope, channel_key, sequence FROM chat_live_deliveries WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	_, receipts := s.db.ExecContext(ctx, `DELETE FROM chat_temporary_receipts WHERE (sender_id, request_key) IN (
		SELECT sender_id, request_key FROM chat_temporary_receipts WHERE created_at <= statement_timestamp() - INTERVAL '1 minute'
		ORDER BY created_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	return errors.Join(messages, receipts)
}
