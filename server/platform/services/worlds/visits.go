package worlds

import (
	"context"
	"database/sql"
)

// SetVisitsOpenTx locks the permanent world and changes its entry policy.
// Admission can revoke issued visits in the same transaction.
func SetVisitsOpenTx(ctx context.Context, tx *sql.Tx, world, owner string, open bool) error {
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM world_states
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL FOR UPDATE`, world, owner).Scan(&id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE world_states SET visits_enabled=$2 WHERE id=$1 AND visits_enabled<>$2`, world, open)
	return err
}

// SetVisitsSuspendedTx changes a gameplay hold without overwriting the
// owner's saved preference. The caller coordinates guest revocations.
func SetVisitsSuspendedTx(ctx context.Context, tx *sql.Tx, world, owner string, suspended bool) error {
	var id string
	return tx.QueryRowContext(ctx, `UPDATE world_states SET visits_suspended=$3
		WHERE id=$1 AND owner_id=$2 AND personal AND NOT temporary AND retired_at IS NULL
		RETURNING id`, world, owner, suspended).Scan(&id)
}
