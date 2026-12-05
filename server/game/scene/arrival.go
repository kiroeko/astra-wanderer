package scene

import (
	"context"
	"database/sql"
)

// RebindContinuationsTx is called after the previous game session has been
// fenced. Unfinished returns receive tickets for the new session.
func RebindContinuationsTx(ctx context.Context, tx *sql.Tx, account, previous, next string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_entry_worlds SET session_id=$3
		WHERE account_id=$1 AND session_id=$2`, account, previous, next); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dungeon_returns SET session_id=$3,next_attempt=statement_timestamp()
		WHERE account_id=$1 AND session_id=$2 AND completed_at IS NULL`, account, previous, next); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE player_world_visit_moves SET session_id=$3,grant_data=NULL,next_attempt=statement_timestamp()
		WHERE account_id=$1 AND session_id=$2 AND NOT arrived AND expires_at>statement_timestamp()`, account, previous, next); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_revival_passages r SET session_id=$3::varchar,grant_data=NULL,
		target_room=COALESCE(NULLIF(r.target_room,''),(SELECT p.target_room FROM room_passages p WHERE p.character_id=r.character_id
			AND p.request_key=r.request_key AND p.session_id=$3::varchar AND p.committed_at IS NOT NULL),'')
		WHERE r.account_id=$1 AND r.session_id=$2 AND r.expires_at>statement_timestamp()`, account, previous, next)
	return err
}

// ConfirmCampaignArrivalTx runs with the authoritative arrival and the
// campaign save update. An issued ticket alone cannot finish a transfer.
func ConfirmCampaignArrivalTx(ctx context.Context, tx *sql.Tx, account, character, world, room string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_revival_passages r WHERE r.account_id=$3 AND r.character_id=$1
		AND (r.target_room=$2 OR EXISTS (SELECT 1 FROM room_passages p WHERE p.character_id=r.character_id
			AND p.request_key=r.request_key AND p.session_id=r.session_id AND p.committed_at IS NOT NULL AND p.target_room=$2))`,
		character, room, account); err != nil {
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

func ConfirmHomeArrivalTx(ctx context.Context, tx *sql.Tx, account, world, room string, owned bool) error {
	if err := ConfirmVisitArrivalTx(ctx, tx, account, world, room); err != nil {
		return err
	}
	if !owned {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE player_saves SET resume_home_world_id=$2::varchar,
		home_landing=CASE WHEN home_landing->>'world'=$2 THEN NULL ELSE home_landing END
		WHERE account_id=$1 AND (resume_home_world_id IS DISTINCT FROM $2 OR home_landing->>'world'=$2)`, account, world)
	return err
}
