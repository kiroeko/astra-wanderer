package presence

import (
	"context"
	"database/sql"
)

// Renew extends the authenticated game session's presence lease.
func Renew(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, account, session string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO account_presence (session_id, account_id, expires_at)
		VALUES ($1, $2, statement_timestamp() + INTERVAL '45 second')
		ON CONFLICT (session_id) DO UPDATE SET expires_at = EXCLUDED.expires_at`, session, account)
	return err
}

// Playing requires a live seat projected by a room authority.
func Playing(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account string) (bool, error) {
	var active bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM online_game_presence WHERE account_id=$1 AND in_game)", account).Scan(&active)
	return active, err
}
