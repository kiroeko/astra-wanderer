package tournaments

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type Phase string

const (
	Opened Phase = "open"
	Ended  Phase = "end"
)

func enqueueTournamentPhase(ctx context.Context, tx *sql.Tx, tournament string, phase Phase, boundary time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tournament_lifecycle_deliveries (tournament_id, listener_key, phase, next_at)
		SELECT $1, listener_key, $2, $3 FROM tournament_lifecycle_listeners WHERE registered_at <= $3`, tournament, phase, boundary)
	return err
}

// The caller holds the tournament row lock. A settled instance must have its
// opening tasks in the queue before any listener can observe its end task.
func enqueueTournamentOpening(ctx context.Context, tx *sql.Tx, tournament string, starts time.Time) error {
	result, err := tx.ExecContext(ctx, `UPDATE tournaments SET open_event_queued = TRUE
		WHERE id = $1 AND open_event_queued = FALSE AND canceled_at IS NULL`, tournament)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return enqueueTournamentPhase(ctx, tx, tournament, Opened, starts)
}

func (s Repository) EnqueueDueOpenings(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM tournaments WHERE open_event_queued = FALSE
		AND canceled_at IS NULL AND starts_at <= statement_timestamp()
		ORDER BY starts_at, id LIMIT 16`)
	if err != nil {
		return err
	}
	ids, err := readIDs(rows)
	if err != nil {
		return err
	}
	var result error
	for _, id := range ids {
		_, err := inTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
			var starts time.Time
			err := tx.QueryRowContext(ctx, `SELECT starts_at FROM tournaments WHERE id = $1 AND open_event_queued = FALSE
				AND canceled_at IS NULL AND starts_at <= statement_timestamp() FOR UPDATE SKIP LOCKED`, id).Scan(&starts)
			if isMissing(err) {
				return struct{}{}, nil
			}
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, enqueueTournamentOpening(ctx, tx, id, starts)
		})
		result = errors.Join(result, err)
		if ctx.Err() != nil {
			return errors.Join(result, ctx.Err())
		}
	}
	return result
}

// SeriesOccurrenceTx returns the immutable series and the next scheduled
// start after an occurrence, when its calendar still has another instance.
func SeriesOccurrenceTx(ctx context.Context, tx *sql.Tx, id string, startsAt time.Time) (Series, *time.Time, error) {
	series, err := scanTournamentSeries(tx.QueryRowContext(ctx, `SELECT `+tournamentSeriesColumns+`
        FROM tournament_series WHERE id = $1`, id))
	if err != nil {
		return Series{}, nil, err
	}
	next, err := series.nextAfter(startsAt)
	if err != nil || !series.hasOccurrence(next) {
		return series.Series, nil, err
	}
	return series.Series, &next, nil
}
