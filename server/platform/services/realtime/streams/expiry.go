package streams

import (
	"context"
	"database/sql"
	"errors"
)

func Prune(ctx context.Context, db *sql.DB) error {
	_, expired := db.ExecContext(ctx, `DELETE FROM realtime_streams WHERE id IN (
		SELECT id FROM realtime_streams WHERE expires_at <= statement_timestamp() ORDER BY expires_at LIMIT 64 FOR UPDATE SKIP LOCKED)`)
	_, members := db.ExecContext(ctx, `DELETE FROM realtime_stream_members WHERE presence_id IN (
		SELECT presence_id FROM realtime_stream_members WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 1024 FOR UPDATE SKIP LOCKED)`)
	messages := PruneMessages(ctx, db)
	_, topics := db.ExecContext(ctx, `DELETE FROM live_topics WHERE topic IN (
		SELECT live.topic FROM live_topics live WHERE live.topic LIKE 'stream:%' AND NOT EXISTS (
			SELECT 1 FROM realtime_streams s WHERE s.id = substring(live.topic FROM 8))
		ORDER BY live.topic LIMIT 1024 FOR UPDATE SKIP LOCKED)`)
	return errors.Join(expired, members, messages, topics)
}
