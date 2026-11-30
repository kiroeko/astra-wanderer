package tournaments

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
)

type Allowance struct {
	AttemptsUsed  uint64 `json:"attempts_used"`
	MaxAttempts   uint64 `json:"max_attempts"`
	ExtraAttempts uint32 `json:"extra_attempts"`
}

type Entry struct {
	Allowance
	*scoring.Value
	Character    string    `json:"character_id"`
	JoinedAt     time.Time `json:"joined_at"`
	Wins         uint64    `json:"wins"`
	Disqualified bool      `json:"disqualified"`
}

func AttemptLimit(base, extra uint32) uint64 {
	if base == 0 {
		return 0
	}
	return uint64(base) + uint64(extra)
}

type WinTarget struct {
	tx          *sql.Tx
	id          string
	maxAttempts uint32
}

func consumeAttempt(ctx context.Context, tx *sql.Tx, tournament string, maxAttempts uint32,
	character string, occurred time.Time, won bool) (bool, error) {
	result, err := tx.ExecContext(ctx, `UPDATE tournament_entries SET attempts_used = attempts_used + 1,
		wins = wins + CASE WHEN $1 THEN 1 ELSE 0 END, revision = revision + 1
		WHERE tournament_id = $2 AND character_id = $3 AND joined_at <= $4 AND NOT disqualified
		AND attempts_used < 18446744073709551615
		AND ($5::bigint = 0 OR attempts_used < $5 + extra_attempts)`, won, tournament, character, occurred, maxAttempts)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (s Repository) Entry(ctx context.Context, tournament, character string) (Entry, error) {
	if !keys.Valid(tournament, 64) || !keys.Valid(character, 64) {
		return Entry{}, ErrInvalid
	}
	entry := Entry{Character: character}
	var base uint32
	var score, secondary *int64
	err := s.db.QueryRowContext(ctx, `SELECT e.joined_at, e.wins, e.attempts_used, e.extra_attempts, t.max_attempts, e.disqualified,
		e.score, e.secondary_score FROM tournament_entries e JOIN tournaments t ON e.tournament_id = t.id
		WHERE e.tournament_id = $1 AND e.character_id = $2`,
		tournament, character).Scan(&entry.JoinedAt, &entry.Wins, &entry.AttemptsUsed, &entry.ExtraAttempts, &base, &entry.Disqualified,
		&score, &secondary)
	if isMissing(err) {
		return Entry{}, ErrNotFound
	}
	entry.Value = scoring.OptionalValue(score, secondary)
	entry.MaxAttempts = AttemptLimit(base, entry.ExtraAttempts)
	return entry, err
}

// Scoring and settlement both lock the tournament before its characters.
func LockWinTargetsTx(ctx context.Context, tx *sql.Tx, mode string, occurredAt time.Time) ([]WinTarget, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, max_attempts FROM tournaments WHERE mode_key = $1 AND starts_at <= $2 AND ends_at > $3
		AND scoring = 'wins' AND settled_at IS NULL AND canceled_at IS NULL ORDER BY id FOR SHARE`, mode, occurredAt, occurredAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []WinTarget
	for rows.Next() {
		target := WinTarget{tx: tx}
		if err := rows.Scan(&target.id, &target.maxAttempts); err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

// RecordWin records a room result on the tournament locked by this writer.
func (target WinTarget) RecordWin(ctx context.Context, character string, occurredAt time.Time) error {
	if target.tx == nil {
		return ErrInvalid
	}
	_, err := consumeAttempt(ctx, target.tx, target.id, target.maxAttempts, character, occurredAt, true)
	return err
}
