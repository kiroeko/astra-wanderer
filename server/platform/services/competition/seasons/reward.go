package seasons

import (
	"context"
	"database/sql"
)

// RecordWinTx updates the lifetime ranking and, when present, the seasonal
// ranking. The enclosing result transaction guards against duplicate wins.
func RecordWinTx(ctx context.Context, tx *sql.Tx, mode, season, character string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO leaderboard_scores (mode_key, season_id, character_id, wins)
		VALUES ($1, '', $2, 1) ON CONFLICT (mode_key, season_id, character_id)
		DO UPDATE SET wins = leaderboard_scores.wins + 1`, mode, character)
	if err != nil || season == "" {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO leaderboard_scores (mode_key, season_id, character_id, wins)
		VALUES ($1, $2, $3, 1) ON CONFLICT (mode_key, season_id, character_id)
		DO UPDATE SET wins = leaderboard_scores.wins + 1`, mode, season, character)
	return err
}
