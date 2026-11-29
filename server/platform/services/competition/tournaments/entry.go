package tournaments

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

var (
	ErrFull              = errors.New("The tournament is full.")
	ErrEntryDisqualified = errors.New("The entry is disqualified from the tournament.")
)

// Enter adds an already-authorized character under the instance lock.
func (s Repository) Enter(ctx context.Context, tournament, character string) error {
	if !keys.Valid(tournament, 64) || !keys.Valid(character, 64) {
		return ErrInvalid
	}
	_, err := inTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		instance, err := LockTx(ctx, tx, tournament, false)
		if err != nil {
			return struct{}{}, err
		}
		if instance.CanceledAt != nil {
			return struct{}{}, ErrCanceled
		}
		var now time.Time
		if err := tx.QueryRowContext(ctx, `SELECT statement_timestamp()`).Scan(&now); err != nil {
			return struct{}{}, err
		}
		if !now.Before(instance.EndsAt) || instance.SeriesID != "" && now.Before(instance.StartsAt) {
			return struct{}{}, ErrConflict
		}
		var disqualified bool
		err = tx.QueryRowContext(ctx, `SELECT disqualified FROM tournament_entries WHERE tournament_id = $1 AND character_id = $2`,
			tournament, character).Scan(&disqualified)
		if err == nil && disqualified {
			return struct{}{}, ErrEntryDisqualified
		}
		if !isMissing(err) {
			return struct{}{}, err
		}
		if instance.MaxEntrants != 0 && instance.EntrantCount >= uint64(instance.MaxEntrants) {
			return struct{}{}, ErrFull
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tournament_entries (tournament_id, character_id, joined_at, scoring, sort_order)
			VALUES ($1, $2, $3, $4, $5)`, tournament, character, now, instance.Scoring, instance.Order); err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE tournaments SET entrant_count = entrant_count + 1 WHERE id = $1`, tournament)
		return struct{}{}, err
	})
	return err
}
