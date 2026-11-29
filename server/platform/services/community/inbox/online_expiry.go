package inbox

import (
	"context"
	"database/sql"
	"errors"
)

func PruneOnline(ctx context.Context, db *sql.DB) error {
	_, subscriptions := db.ExecContext(ctx, `DELETE FROM online_notification_subscriptions WHERE id IN (
		SELECT id FROM online_notification_subscriptions WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 1024 FOR UPDATE SKIP LOCKED)`)
	_, deliveries := db.ExecContext(ctx, `DELETE FROM online_notification_deliveries WHERE id IN (
		SELECT id FROM online_notification_deliveries WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	return errors.Join(subscriptions, deliveries)
}
