// Package accesschanges records committed access changes for room hosts.
package accesschanges

import (
	"context"
	"database/sql"
)

const Topic = "room-access"
const SweepSize = 32

// A single revision row orders committed changes across accounts and hosts.
// An account only needs its latest entry because readers inspect current state.
func RecordTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `WITH changed AS (
		INSERT INTO live_topics (topic) VALUES ($1)
		ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1 RETURNING revision
	)
	INSERT INTO room_access_changes (account_id, revision) SELECT $2, revision FROM changed
	ON CONFLICT (account_id) DO UPDATE SET revision = EXCLUDED.revision`, Topic, account)
	return err
}

func Bookmark(ctx context.Context, db *sql.DB) (int64, error) {
	var revision int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM live_topics WHERE topic = $1), 0)`,
		Topic).Scan(&revision)
	return revision, err
}

func Read(ctx context.Context, db *sql.DB, after int64) (map[string]struct{}, int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT account_id, revision FROM room_access_changes WHERE revision > $1
		ORDER BY revision LIMIT $2`, after, SweepSize)
	if err != nil {
		return nil, after, err
	}
	defer rows.Close()
	var accounts map[string]struct{}
	for rows.Next() {
		var account string
		if err := rows.Scan(&account, &after); err != nil {
			return nil, after, err
		}
		if accounts == nil {
			accounts = make(map[string]struct{})
		}
		accounts[account] = struct{}{}
	}
	return accounts, after, rows.Err()
}
