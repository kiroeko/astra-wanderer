package quests

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func (catalog Catalog) MainQuest(cursors map[string]Cursor) (Definition, bool) {
	for _, quest := range catalog {
		if quest.Kind == "main" && cursors[quest.Key].Entered {
			return quest, true
		}
	}
	return Definition{}, false
}

func LockProgressTx(ctx context.Context, tx *sql.Tx, account string) error {
	var id string
	return tx.QueryRowContext(ctx, `SELECT account_id FROM player_saves WHERE account_id=$1 FOR NO KEY UPDATE`, account).Scan(&id)
}

func OpenMainRunTx(ctx context.Context, tx *sql.Tx, account, quest, world string) error {
	if err := admission.SetVisitsSuspendedTx(ctx, tx, world, account, true); err != nil {
		return err
	}
	// Like room events, quest participation is timestamped by the host.
	_, err := tx.ExecContext(ctx, `INSERT INTO player_main_quest_runs(account_id,quest_key,world_id,started_at) VALUES($1,$2,$3,$4)`,
		account, quest, world, time.Now().UTC())
	return err
}

func CloseMainRunTx(ctx context.Context, tx *sql.Tx, account, quest string) error {
	var world string
	if err := tx.QueryRowContext(ctx, `UPDATE player_main_quest_runs SET ended_at=GREATEST(started_at,$3)
		WHERE account_id=$1 AND quest_key=$2 AND ended_at IS NULL RETURNING world_id`,
		account, quest, time.Now().UTC()).Scan(&world); err != nil {
		return err
	}
	return admission.SetVisitsSuspendedTx(ctx, tx, world, account, false)
}

func ReadMainWorld(ctx context.Context, db RowReader, account, quest string) (string, error) {
	var world string
	err := db.QueryRowContext(ctx, `SELECT world_id FROM player_main_quest_runs
		WHERE account_id=$1 AND quest_key=$2 AND ended_at IS NULL`, account, quest).Scan(&world)
	return world, err
}

type RowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func PauseOtherDialoguesTx(ctx context.Context, tx *sql.Tx, account, quest string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_quests SET playing=FALSE
		WHERE account_id=$1 AND quest_key<>$2 AND playing`, account, quest)
	return err
}

func CloseActiveMainRunTx(ctx context.Context, tx *sql.Tx, account string) error {
	var quest string
	err := tx.QueryRowContext(ctx, `SELECT quest_key FROM player_main_quest_runs
		WHERE account_id=$1 AND ended_at IS NULL`, account).Scan(&quest)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	return CloseMainRunTx(ctx, tx, account, quest)
}
