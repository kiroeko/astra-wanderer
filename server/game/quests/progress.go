package quests

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/scene"
)

func WriteProgressTx(ctx context.Context, tx *sql.Tx, account, quest string, cursor Cursor) error {
	_, err := tx.ExecContext(ctx, `WITH updated AS (
		UPDATE player_quests SET step_key=$3::varchar, entered=$4, completed=$5, playing=$6, objective_count=$7, entry_authorized=$9,
		step_since=CASE WHEN step_key <> $3::varchar THEN $8::timestamptz ELSE step_since END
		WHERE account_id=$1 AND quest_key=$2 RETURNING attempt
	) DELETE FROM player_quest_participation WHERE attempt IN (SELECT attempt FROM updated) AND $5`,
		account, quest, cursor.Step, cursor.Entered, cursor.Completed,
		cursor.Playing, cursor.Count, time.Now().UTC(), cursor.EntryAuthorized)
	return err
}

// LockObjectiveCountTx reads the count after pending combat updates commit.
func LockObjectiveCountTx(ctx context.Context, tx *sql.Tx, account, quest string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT objective_count FROM player_quests
		WHERE account_id=$1 AND quest_key=$2 FOR UPDATE`, account, quest).Scan(&count)
	return count, err
}

func RestartTx(ctx context.Context, tx *sql.Tx, account, quest, initial string) (Cursor, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_quest_participation WHERE attempt=(
		SELECT attempt FROM player_quests WHERE account_id=$1 AND quest_key=$2)`, account, quest); err != nil {
		return Cursor{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_quest_defeats WHERE account_id=$1 AND quest_key=$2`, account, quest); err != nil {
		return Cursor{}, err
	}
	return scanQuestCursor(tx.QueryRowContext(ctx, `UPDATE player_quests SET attempt=DEFAULT,step_key=$3,entered=FALSE,
		entry_authorized=FALSE,playing=FALSE,objective_count=0,retry_room_id=NULL,step_since=clock_timestamp() WHERE account_id=$1 AND quest_key=$2
		RETURNING `+questCursorColumns, account, quest, initial))
}

func WriteRewardReceiptTx(ctx context.Context, tx *sql.Tx, account, quest string, receipt []byte) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_quests SET reward_receipt=$3::jsonb WHERE account_id=$1 AND quest_key=$2`, account, quest, receipt)
	return err
}

func Completed(ctx context.Context, db RowReader, account, quest string) (bool, error) {
	var completed bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM player_quests WHERE account_id=$1 AND quest_key=$2 AND completed)`,
		account, quest).Scan(&completed)
	return completed, err
}

func SetOriginTx(ctx context.Context, tx *sql.Tx, account, quest string, landing *scene.Landing) error {
	var raw []byte
	if landing != nil {
		var err error
		raw, err = json.Marshal(landing)
		if err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_quests SET origin=$3::jsonb WHERE account_id=$1 AND quest_key=$2`, account, quest, raw)
	return err
}

func BindWorldTx(ctx context.Context, tx *sql.Tx, account, quest, world string) error {
	_, err := tx.ExecContext(ctx, `WITH bound AS (
		UPDATE player_quests SET world_id=NULLIF($3,'') WHERE account_id=$1 AND quest_key=$2 RETURNING attempt,world_id
	) UPDATE player_quest_participation p SET world_id=bound.world_id FROM bound
		WHERE p.attempt=bound.attempt AND p.ended_at IS NULL AND bound.world_id IS NOT NULL`, account, quest, world)
	return err
}

func KeepDungeonForRetryTx(ctx context.Context, tx *sql.Tx, account, quest, room string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_quests SET retry_room_id=$3 WHERE account_id=$1 AND quest_key=$2`, account, quest, room)
	return err
}

func ClearDungeonRetry(ctx context.Context, db *sql.DB, account, room string) error {
	_, err := db.ExecContext(ctx, `UPDATE player_quests SET retry_room_id=NULL WHERE account_id=$1 AND retry_room_id=$2`, account, room)
	return err
}

func AbandonTx(ctx context.Context, tx *sql.Tx, account, quest string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM player_quests WHERE account_id=$1 AND quest_key=$2`, account, quest)
	return err
}

func ReadRevision(ctx context.Context, db RowReader, account string) (uint64, error) {
	var revision uint64
	err := db.QueryRowContext(ctx, `SELECT quest_revision FROM player_saves WHERE account_id=$1`, account).Scan(&revision)
	return revision, err
}

func AdvanceRevisionTx(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET quest_revision=quest_revision+1 WHERE account_id=$1`, account)
	return err
}
