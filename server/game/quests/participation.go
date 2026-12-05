package quests

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// ParticipateTx changes the active cursor and records the interval used to
// qualify durable combat results by when they happened.
func ParticipateTx(ctx context.Context, tx *sql.Tx, account, quest string, entered bool) error {
	var attempt int64
	var world string
	err := tx.QueryRowContext(ctx, `UPDATE player_quests SET entered=$3,entry_authorized=$3,playing=playing AND $3
		WHERE account_id=$1 AND quest_key=$2 AND NOT completed RETURNING attempt,COALESCE(world_id,'')`,
		account, quest, entered).Scan(&attempt, &world)
	if postgres.IsMissing(err) {
		return postgres.ErrConflict
	}
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if entered {
		return openParticipation(ctx, tx, attempt, world, now)
	}
	_, err = tx.ExecContext(ctx, `UPDATE player_quest_participation SET ended_at=GREATEST(started_at,$2)
		WHERE attempt=$1 AND ended_at IS NULL`, attempt, now)
	return err
}

func openParticipation(ctx context.Context, tx *sql.Tx, attempt int64, world string, at time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_quest_participation (attempt,world_id,started_at)
		VALUES ($1,NULLIF($2,''),$3) ON CONFLICT (attempt) WHERE ended_at IS NULL DO NOTHING`, attempt, world, at)
	return err
}
