package seasons

import (
	"context"
	"database/sql"
)

func RetireCharactersTx(ctx context.Context, tx *sql.Tx, characters []string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM leaderboard_scores WHERE character_id = ANY($1::varchar[])`, characters)
	return err
}
