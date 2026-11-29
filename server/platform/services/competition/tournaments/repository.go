// Package tournaments owns organized competition schedules and instance state
// using the platform's shared PostgreSQL transaction.
package tournaments

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

var (
	ErrInvalid  = errors.New("invalid request")
	ErrNotFound = errors.New("record not found")
	ErrConflict = errors.New("record already exists or has changed")
)

type Repository struct{ db *sql.DB }

func New(db *sql.DB) Repository { return Repository{db: db} }

type rowScanner interface{ Scan(...any) error }
type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func duplicateRecord(err error) error {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && state.SQLState() == "23505" {
		return ErrConflict
	}
	return err
}

func scoreError(err error) error {
	switch {
	case errors.Is(err, scoring.ErrInvalid):
		return ErrInvalid
	case errors.Is(err, scoring.ErrOverflow):
		return ErrConflict
	default:
		return err
	}
}

func inTx[T any](ctx context.Context, db *sql.DB, run func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	value, err := run(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}

func (s Repository) Get(ctx context.Context, id string) (Instance, error) {
	if !keys.Valid(id, 64) {
		return Instance{}, ErrInvalid
	}
	return readInstance(ctx, s.db, id, "")
}

func ReadTx(ctx context.Context, tx *sql.Tx, id string) (Instance, error) {
	return readInstance(ctx, tx, id, "")
}

// LockTx acquires the instance before entry and character locks.
func LockTx(ctx context.Context, tx *sql.Tx, id string, shared bool) (Instance, error) {
	lock := "FOR UPDATE"
	if shared {
		lock = "FOR SHARE"
	}
	return readInstance(ctx, tx, id, lock)
}

func readInstance(ctx context.Context, reader rowQuery, id, lock string) (Instance, error) {
	return scanTournament(reader.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1 `+lock, id))
}

func readIDs(rows *sql.Rows) ([]string, error) {
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
