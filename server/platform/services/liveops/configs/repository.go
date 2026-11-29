// Package configs owns gameplay configuration releases, schema contracts and
// account audiences. Callers configure operator access and subscribers.
package configs

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
)

var (
	ErrInvalid  = errors.New("invalid request")
	ErrNotFound = errors.New("record not found")
	ErrConflict = errors.New("record already exists or has changed")
)

const maxValueBytes = 16 << 10

type Repository struct {
	db            *sql.DB
	changed       func(context.Context, *sql.Tx, string) error
	configSchemas sync.Map
	segmentMu     sync.RWMutex
	segments      map[string]SegmentDefinition
	segmentFilter string
}

// New binds the shared database and an optional transactional change effect.
// The effect can stage a subscriber wake and must use the supplied transaction.
func New(db *sql.DB, changed func(context.Context, *sql.Tx, string) error) *Repository {
	return &Repository{db: db, changed: changed}
}

func (s *Repository) notify(ctx context.Context, tx *sql.Tx, key string) error {
	if s.changed == nil {
		return nil
	}
	return s.changed(ctx, tx, key)
}

type rowScanner interface{ Scan(...any) error }

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

func sqlState(err error) string {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return ""
}

func validObject(value json.RawMessage) bool {
	if len(value) > 4*maxValueBytes || !bytes.HasPrefix(bytes.TrimSpace(value), []byte{'{'}) {
		return false
	}
	var compact bytes.Buffer
	return json.Compact(&compact, value) == nil && compact.Len() <= maxValueBytes
}

func inTx[T any](ctx context.Context, repository *Repository, work func(*sql.Tx) (T, error)) (T, error) {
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
