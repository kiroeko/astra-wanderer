// Package topics advances durable subscription revisions within a transaction.
package topics

import (
	"context"
	"database/sql"
)

type Writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

const advance = `INSERT INTO live_topics (topic) VALUES ($1)
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`

func Advance(ctx context.Context, db Writer, topic string) error {
	_, err := db.ExecContext(ctx, advance, topic)
	return err
}

func AdvanceOnChange(ctx context.Context, db Writer, topic string, result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return Advance(ctx, db, topic)
}

func NextTx(ctx context.Context, tx *sql.Tx, topic string) (uint64, error) {
	var revision uint64
	err := tx.QueryRowContext(ctx, advance+` RETURNING revision`, topic).Scan(&revision)
	return revision, err
}
