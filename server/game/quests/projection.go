package quests

import (
	"context"
	"database/sql"
)

type RoomProjection struct {
	Room, Account string
	Generation    int64
	Activity      []byte
	Retire        bool
	appliedHost   sql.NullString
}

func QueueProjectionTx(ctx context.Context, tx *sql.Tx, room, account string, activity []byte, retire bool) (RoomProjection, error) {
	projection := RoomProjection{Room: room, Account: account}
	err := tx.QueryRowContext(ctx, `INSERT INTO player_quest_room_projections (room_id, account_id, activity, retire)
		VALUES ($1, $2, $3::jsonb, $4) ON CONFLICT (room_id, account_id) DO UPDATE SET
			generation=EXCLUDED.generation, retire=player_quest_room_projections.retire OR EXCLUDED.retire,
			activity=CASE WHEN player_quest_room_projections.retire THEN NULL ELSE EXCLUDED.activity END,
			applied_host=NULL, updated_at=clock_timestamp(), retry_after=clock_timestamp()
		RETURNING generation, activity, retire`, room, account, activity, retire).
		Scan(&projection.Generation, &projection.Activity, &projection.Retire)
	return projection, err
}

func RetirementPending(ctx context.Context, db RowReader, room, account string) (bool, error) {
	var retiring bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM player_quest_room_projections
		WHERE room_id=$1 AND account_id=$2 AND retire)`, room, account).Scan(&retiring)
	return retiring, err
}

func PendingProjections(ctx context.Context, db *sql.DB, rooms []string, host string) ([]RoomProjection, error) {
	rows, err := db.QueryContext(ctx, `SELECT room_id, account_id, generation, activity, retire, applied_host
		FROM player_quest_room_projections WHERE room_id=ANY($1::varchar[]) AND applied_host IS DISTINCT FROM $2
		AND retry_after<=statement_timestamp() ORDER BY retry_after, generation LIMIT 32`, rooms, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []RoomProjection
	for rows.Next() {
		var p RoomProjection
		if err := rows.Scan(&p.Room, &p.Account, &p.Generation, &p.Activity, &p.Retire, &p.appliedHost); err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

// Keep the desired state so a different host can replay it after recovery.
func AcknowledgeProjection(ctx context.Context, db *sql.DB, p RoomProjection, host string) error {
	_, err := db.ExecContext(ctx, `UPDATE player_quest_room_projections SET applied_host=$4
		WHERE room_id=$1 AND account_id=$2 AND generation=$3 AND applied_host IS NOT DISTINCT FROM $5`,
		p.Room, p.Account, p.Generation, host, p.appliedHost)
	return err
}

func RetryProjection(ctx context.Context, db *sql.DB, p RoomProjection, host string) error {
	_, err := db.ExecContext(ctx, `UPDATE player_quest_room_projections
		SET retry_after=clock_timestamp()+interval '3 seconds' WHERE room_id=$1 AND account_id=$2 AND generation=$3
		AND applied_host IS DISTINCT FROM $4 AND applied_host IS NOT DISTINCT FROM $5`,
		p.Room, p.Account, p.Generation, host, p.appliedHost)
	return err
}

func PruneProjections(ctx context.Context, db *sql.DB, localRooms []string) error {
	// Hosted rows cover rooms between authorities. Standalone rooms are
	// protected by the local list. The grace covers concurrent publication.
	_, err := db.ExecContext(ctx, `DELETE FROM player_quest_room_projections WHERE generation IN (
		SELECT p.generation FROM player_quest_room_projections p WHERE p.updated_at<statement_timestamp()-interval '1 day'
		AND p.room_id<>ALL($1::varchar[]) AND NOT EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.id=p.room_id)
		ORDER BY p.updated_at, p.generation LIMIT 128 FOR UPDATE OF p SKIP LOCKED)`, localRooms)
	return err
}
