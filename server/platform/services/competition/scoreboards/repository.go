// Package scoreboards owns standalone board definitions, ranking, windows and
// score receipts. It shares the platform database without knowing HTTP or game
// rules. The caller controls authorization and any cross-domain transaction.
package scoreboards

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

var (
	ErrInvalid  = errors.New("invalid request")
	ErrNotFound = errors.New("record not found")
	ErrConflict = errors.New("record already exists or has changed")
)

// Repository uses the application's PostgreSQL connection pool.
type Repository struct{ db *sql.DB }

func New(db *sql.DB) Repository { return Repository{db: db} }

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type rowScanner interface{ Scan(...any) error }

func isMissing(err error) bool { return errors.Is(err, sql.ErrNoRows) }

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

func lockParticipant(ctx context.Context, tx *sql.Tx, participant string) error {
	var locked string
	err := tx.QueryRowContext(ctx, `SELECT p.id FROM scoreboard_participants p JOIN accounts a ON a.id = p.account_id
		WHERE p.id = $1 AND a.deletion_requested_at IS NULL FOR UPDATE OF p`, participant).Scan(&locked)
	if isMissing(err) {
		return ErrNotFound
	}
	return err
}

// LookupDefinitions returns the requested board instances in their original
// order, omitting duplicate and missing IDs.
func (s Repository) LookupDefinitions(ctx context.Context, ids []string) ([]Board, error) {
	if len(ids) > 64 {
		return nil, ErrInvalid
	}
	for _, id := range ids {
		if !ValidID(id) {
			return nil, ErrInvalid
		}
	}
	boards := make([]Board, 0, len(ids))
	if len(ids) == 0 {
		return boards, nil
	}
	rows, err := s.db.QueryContext(ctx, `WITH requested AS (
        SELECT id AS target_id, min(position) AS position
        FROM unnest($1::varchar[]) WITH ORDINALITY AS input(id, position)
        GROUP BY id
    ) SELECT `+scoreboardColumns+`
        FROM requested JOIN scoreboards ON id = target_id ORDER BY requested.position`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		board, err := scanScoreboard(rows)
		if err != nil {
			return nil, err
		}
		boards = append(boards, board)
	}
	return boards, rows.Err()
}
