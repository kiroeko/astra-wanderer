// Package inbox owns durable player notifications and their write receipts.
package inbox

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var (
	ErrInvalid   = errors.New("invalid request")
	ErrConflict  = errors.New("record already exists or has changed")
	ErrNotFound  = errors.New("record not found")
	ErrForbidden = errors.New("permission denied")
)

type Repository struct{ db *sql.DB }

func New(db *sql.DB) Repository { return Repository{db: db} }

// Topic identifies the durable notification revision for an account.
func Topic(account string) string { return "inbox:" + account }

type rowScanner interface{ Scan(...any) error }

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func sqlState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}

func lockAccounts(ctx context.Context, tx *sql.Tx, accounts ...string) error {
	err := identity.LockAccounts(ctx, tx, accounts...)
	if isMissing(err) {
		return ErrNotFound
	}
	return err
}

func inTx[T any](ctx context.Context, repository Repository, work func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := repository.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	result, err := work(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return result, nil
}

func wake(ctx context.Context, tx *sql.Tx, topic string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO live_topics (topic) VALUES ($1)
        ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, topic)
	return err
}

func markChanged(ctx context.Context, tx *sql.Tx, topic string, result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return wake(ctx, tx, topic)
}
