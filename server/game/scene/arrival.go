package scene

import (
	"context"
	"database/sql"
)

// RebindContinuationsTx is called after the previous game session has been
// fenced. Unfinished visits receive tickets for the new session.
func RebindContinuationsTx(ctx context.Context, tx *sql.Tx, account, previous, next string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_entry_worlds SET session_id=$3
		WHERE account_id=$1 AND session_id=$2`, account, previous, next); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_returns SET session_id=$3,next_attempt=statement_timestamp()
		WHERE account_id=$1 AND session_id=$2 AND completed_at IS NULL`, account, previous, next); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET session_id=$3,grant_data=NULL,next_attempt=statement_timestamp()
		WHERE account_id=$1 AND session_id=$2 AND NOT arrived AND expires_at>statement_timestamp()`,
		account, previous, next)
	return err
}

// ConfirmCampaignArrivalTx runs with the authoritative arrival and the
// campaign save update. An issued ticket alone cannot finish a transfer.
func ConfirmCampaignArrivalTx(ctx context.Context, tx *sql.Tx, account, character, world, room string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_revival_passages
		WHERE character_id=$1 AND grant_data->'room'->>'id'=$2`, character, room); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_returns SET completed_at=statement_timestamp(),next_attempt=NULL
		WHERE character_id=$1 AND world_id=$2 AND target_room=$3 AND completed_at IS NULL`, character, world, room); err != nil {
		return err
	}
	return ConfirmVisitArrivalTx(ctx, tx, account, world, room)
}

func ConfirmVisitArrivalTx(ctx context.Context, tx *sql.Tx, account, world, room string) error {
	_, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET arrived=TRUE WHERE account_id=$1
		AND target_world=$2 AND target_room=$3 AND NOT arrived`, account, world, room)
	return err
}

func ConfirmHomeArrivalTx(ctx context.Context, tx *sql.Tx, account, world, room string) error {
	if err := ConfirmVisitArrivalTx(ctx, tx, account, world, room); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET home_landing=NULL WHERE account_id=$1
		AND home_landing->>'world'=$2`, account, world)
	return err
}
