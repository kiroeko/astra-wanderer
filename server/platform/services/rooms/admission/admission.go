// Package admission owns the per-mode gate shared by room and match hosts.
package admission

import (
	"context"
	"database/sql"
	"errors"
	"hash/fnv"
	"time"
)

var ErrPaused = errors.New("mode is paused for new admission")

type State struct {
	Mode      string     `json:"mode"`
	Paused    bool       `json:"paused"`
	ChangedAt *time.Time `json:"changed_at,omitempty"`
}

type stateReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Check is an instantaneous check for fast rejection before handling new work.
func Check(ctx context.Context, db stateReader, mode string) error {
	var paused bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT 1 FROM mode_admission WHERE mode_key = $1 AND paused)`, mode).Scan(&paused)
	if err != nil {
		return err
	}
	if paused {
		return ErrPaused
	}
	return nil
}

func gateKey(mode string) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(mode))
	return int64(0x4100000000000000 | hash.Sum64()&0x00ffffffffffffff)
}

// RequireOpen fences a durable admission until its read-committed transaction
// ends. Read the mode after acquiring the lock to see a concurrent pause.
func RequireOpen(ctx context.Context, tx *sql.Tx, mode string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, gateKey(mode)); err != nil {
		return err
	}
	return Check(ctx, tx, mode)
}

// Set serializes an operator change against that mode's admissions. The caller
// can include its audit and request receipt in the same transaction.
func Set(ctx context.Context, tx *sql.Tx, mode string, paused bool) (State, error) {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, gateKey(mode)); err != nil {
		return State{}, err
	}
	state := State{Mode: mode, Paused: paused}
	err := tx.QueryRowContext(ctx, `INSERT INTO mode_admission (mode_key, paused) VALUES ($1, $2)
        ON CONFLICT (mode_key) DO UPDATE SET paused = EXCLUDED.paused,
            changed_at = CASE WHEN mode_admission.paused <> EXCLUDED.paused
                              THEN statement_timestamp() ELSE mode_admission.changed_at END
        RETURNING changed_at`, mode, paused).Scan(&state.ChangedAt)
	return state, err
}

// List returns the stored overrides for the caller's configured modes.
func List(ctx context.Context, db *sql.DB, modes []string) (map[string]State, error) {
	rows, err := db.QueryContext(ctx, `SELECT mode_key, paused, changed_at FROM mode_admission WHERE mode_key = ANY($1)`, modes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]State, len(modes))
	for rows.Next() {
		var state State
		if err := rows.Scan(&state.Mode, &state.Paused, &state.ChangedAt); err != nil {
			return nil, err
		}
		result[state.Mode] = state
	}
	return result, rows.Err()
}
