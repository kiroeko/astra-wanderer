// Package matchmaking owns the durable queue, proposals and placement receipts.
package matchmaking

import (
	"context"
	"database/sql"
	"errors"
)

var (
	ErrInvalid             = errors.New("invalid request")
	ErrConflict            = errors.New("record already exists or has changed")
	ErrBusy                = errors.New("room is busy")
	ErrConfirmationExpired = errors.New("confirmation has expired")
)

type Repository struct {
	db *sql.DB
}

func New(db *sql.DB) Repository { return Repository{db: db} }

type rowScanner interface{ Scan(...any) error }

type statementWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func duplicateTicket(err error) error {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && state.SQLState() == "23505" {
		return ErrConflict
	}
	return err
}

func inTx[T any](ctx context.Context, r Repository, operation func(*sql.Tx) (T, error)) (T, error) {
	var zero T
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	value, err := operation(tx)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return value, nil
}

const topicPrefix = "match:"

func Topic(account string) string { return topicPrefix + account }
