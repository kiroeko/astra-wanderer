package tournaments

import (
	"context"
	"database/sql"
)

func (s Repository) ClaimDueSettlements(ctx context.Context) ([]string, error) {
	// Move due instances behind other eligible work before attempting a close.
	// A blocked dependency or interrupted worker releases its claim after the delay.
	rows, err := s.db.QueryContext(ctx, `WITH due AS (
		SELECT id FROM tournaments WHERE settled_at IS NULL AND canceled_at IS NULL
		AND ends_at <= statement_timestamp() - INTERVAL '5 seconds'
		AND COALESCE(settlement_retry_at, ends_at) <= statement_timestamp()
		ORDER BY COALESCE(settlement_retry_at, ends_at), id LIMIT 16 FOR UPDATE SKIP LOCKED
	) UPDATE tournaments t SET settlement_retry_at = statement_timestamp() + INTERVAL '5 seconds'
	FROM due WHERE t.id = due.id RETURNING t.id`)
	if err != nil {
		return nil, err
	}
	return readIDs(rows)
}

func LockDueSettlementTx(ctx context.Context, tx *sql.Tx, id string) (Instance, error) {
	return scanTournament(tx.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1
        AND ends_at <= statement_timestamp() - INTERVAL '5 seconds' FOR UPDATE`, id))
}

// WinnerTx reads the first ranked qualifying entry under the instance lock.
func WinnerTx(ctx context.Context, tx *sql.Tx, id string) (string, error) {
	var winner string
	err := tx.QueryRowContext(ctx, `SELECT character_id FROM tournament_entries WHERE tournament_id = $1 AND ranked
        AND (scoring = 'score' OR wins > 0) ORDER BY rank_primary, rank_secondary, character_id LIMIT 1`, id).Scan(&winner)
	if isMissing(err) {
		return "", nil
	}
	return winner, err
}

// CompleteSettlementTx publishes the final result and queues lifecycle
// deliveries. The caller holds the instance lock and has staged any prize.
func CompleteSettlementTx(ctx context.Context, tx *sql.Tx, t Instance, winner string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE tournaments SET winner_id = NULLIF($1, ''), settled_at = statement_timestamp() WHERE id = $2`, winner, t.ID); err != nil {
		return err
	}
	if err := enqueueTournamentOpening(ctx, tx, t.ID, t.StartsAt); err != nil {
		return err
	}
	return enqueueTournamentPhase(ctx, tx, t.ID, Ended, t.EndsAt)
}
