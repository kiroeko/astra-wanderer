package worlds

import (
	"context"
	"database/sql"
)

// RetireTemporaryTx fences future reads and updates while hosts release their
// references. Retiring a previously retired world is idempotent.
func RetireTemporaryTx(ctx context.Context, tx *sql.Tx, owner, world string) error {
	result, err := tx.ExecContext(ctx, `UPDATE world_states SET retired_at=COALESCE(retired_at,clock_timestamp())
		WHERE id=$1 AND owner_id=$2 AND temporary`, world, owner)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	return err
}

func RetiredTemporaryIDs(ctx context.Context, db *sql.DB, modes []string, limit int) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT id FROM world_states WHERE retired_at IS NOT NULL AND mode_key=ANY($1::varchar[])
		ORDER BY retired_at,id LIMIT $2`, modes, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// DeleteRetiredTemporary removes the world once the room directory has released
// it. A live directory reference protects the row with its foreign key.
func DeleteRetiredTemporary(ctx context.Context, db *sql.DB, world string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM world_states WHERE id=$1 AND temporary AND retired_at IS NOT NULL`, world)
	return err
}
