package tournaments

import (
	"context"
	"database/sql"
)

// LockForAccountRetirementTx takes the same order as tournament settlement:
// affected rounds first, then the caller locks the account and characters.
func LockForAccountRetirementTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `SELECT t.id FROM tournaments t WHERE EXISTS (
		SELECT 1 FROM tournament_entries e JOIN characters c ON c.id = e.character_id
		WHERE e.tournament_id = t.id AND c.account_id = $1
	) OR t.winner_id IN (SELECT id FROM characters WHERE account_id = $1) ORDER BY t.id FOR UPDATE`, account)
	return err
}

func RetireCharactersTx(ctx context.Context, tx *sql.Tx, characters []string) error {
	if _, err := tx.ExecContext(ctx, `WITH removed AS (DELETE FROM tournament_entries WHERE character_id = ANY($1::varchar[]) RETURNING tournament_id),
		counts AS (SELECT tournament_id, COUNT(*) AS removed_count FROM removed GROUP BY tournament_id)
		UPDATE tournaments t SET entrant_count = entrant_count - counts.removed_count FROM counts WHERE t.id = counts.tournament_id`, characters); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tournaments SET winner_id = NULL WHERE winner_id = ANY($1::varchar[])`, characters)
	return err
}
