package chat

import (
	"context"
	"database/sql"
)

func RetireAccountTx(ctx context.Context, tx *sql.Tx, account string) error {
	if _, err := tx.ExecContext(ctx, `WITH removed AS (DELETE FROM chat_messages WHERE sender_id = $1 RETURNING scope, channel_key)
		INSERT INTO live_topics (topic) SELECT DISTINCT 'chat:' || scope || ':' || channel_key FROM removed ORDER BY 1
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, account); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `WITH removed AS (DELETE FROM chat_channel_presence WHERE session_id IN (
		SELECT id FROM auth_sessions WHERE account_id = $1) RETURNING channel_scope, channel_key)
		INSERT INTO live_topics (topic) SELECT DISTINCT 'chat-members:' || channel_scope || ':' || channel_key FROM removed ORDER BY 1
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, account)
	return err
}
