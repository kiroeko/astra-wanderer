package dungeons

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type PartyCheck struct{ Party, Room string }

func EndUnstartedParties(ctx context.Context, db *sql.DB, activity string) error {
	_, err := db.ExecContext(ctx, `UPDATE dungeon_parties SET ended_at=statement_timestamp()
		WHERE activity_key=$1 AND NOT started AND ended_at IS NULL`, activity)
	return err
}

func ClaimPartyChecks(ctx context.Context, db *sql.DB) ([]PartyCheck, error) {
	return postgres.InTx(ctx, db, func(tx *sql.Tx) ([]PartyCheck, error) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM dungeon_parties WHERE id IN (SELECT id FROM dungeon_parties
			WHERE ended_at <= statement_timestamp()-interval '1 day' ORDER BY ended_at,id LIMIT 128 FOR UPDATE SKIP LOCKED)`); err != nil {
			return nil, err
		}
		rows, err := tx.QueryContext(ctx, `UPDATE dungeon_parties SET check_after=statement_timestamp()+interval '1 minute'
			WHERE id IN (SELECT id FROM dungeon_parties WHERE ended_at IS NULL AND check_after<=statement_timestamp()
				ORDER BY check_after,id LIMIT 32 FOR UPDATE SKIP LOCKED) RETURNING id, COALESCE(activity_room,'')`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var batch []PartyCheck
		for rows.Next() {
			var current PartyCheck
			if err := rows.Scan(&current.Party, &current.Room); err != nil {
				return nil, err
			}
			batch = append(batch, current)
		}
		return batch, rows.Err()
	})
}

func EndExpiredParty(ctx context.Context, db *sql.DB, check PartyCheck) error {
	_, err := db.ExecContext(ctx, `UPDATE dungeon_parties SET ended_at=statement_timestamp()
		WHERE id=$1 AND ended_at IS NULL AND activity_room IS NOT DISTINCT FROM NULLIF($2,'')
		AND ready_until<=statement_timestamp()`, check.Party, check.Room)
	return err
}
