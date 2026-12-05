package formations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type RoomProjection struct {
	Room, Account, Signal string
	Revision              uint64
	Payload               []byte
	appliedHost           sql.NullString
}

type ProjectionStore interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// QueueProjectionTx records an already reserved revision in the same
// transaction as the desired character state.
func QueueProjectionTx(ctx context.Context, tx *sql.Tx, room, account string, revision uint64, signal string, command any) (RoomProjection, error) {
	payload, err := json.Marshal(command)
	if err != nil || len(payload) > netcode.MaxRoomSignalBytes {
		return RoomProjection{}, errors.Join(postgres.ErrInvalid, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO player_formation_room_projections (room_id,account_id,revision,signal,payload)
		VALUES($1,$2,$3,$4,$5::jsonb) ON CONFLICT(room_id,account_id) DO UPDATE SET
		revision=EXCLUDED.revision,signal=EXCLUDED.signal,payload=EXCLUDED.payload,applied_host=NULL,
		updated_at=clock_timestamp(),retry_after=clock_timestamp()`, room, account, revision, signal, payload)
	return RoomProjection{Room: room, Account: account, Revision: revision, Signal: signal, Payload: payload}, err
}

func PendingProjection(ctx context.Context, db ProjectionStore, room, account, host string) (RoomProjection, error) {
	projection := RoomProjection{Room: room, Account: account}
	err := db.QueryRowContext(ctx, `SELECT revision,signal,payload,applied_host FROM player_formation_room_projections
		WHERE room_id=$1 AND account_id=$2 AND applied_host IS DISTINCT FROM $3`, room, account, host).
		Scan(&projection.Revision, &projection.Signal, &projection.Payload, &projection.appliedHost)
	if postgres.IsMissing(err) {
		err = nil
	}
	return projection, err
}

func AcknowledgeProjection(ctx context.Context, db ProjectionStore, p RoomProjection, host string) error {
	_, err := db.ExecContext(ctx, `UPDATE player_formation_room_projections SET applied_host=$4
		WHERE room_id=$1 AND account_id=$2 AND revision=$3 AND applied_host IS NOT DISTINCT FROM $5`,
		p.Room, p.Account, p.Revision, host, p.appliedHost)
	return err
}

func PendingProjections(ctx context.Context, db *sql.DB, rooms []string, host string) ([]RoomProjection, error) {
	rows, err := db.QueryContext(ctx, `SELECT room_id,account_id,revision,signal,payload,applied_host FROM player_formation_room_projections
		WHERE room_id=ANY($1::varchar[]) AND applied_host IS DISTINCT FROM $2 AND retry_after<=statement_timestamp()
		ORDER BY retry_after, revision LIMIT 32`, rooms, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []RoomProjection
	for rows.Next() {
		var p RoomProjection
		if err := rows.Scan(&p.Room, &p.Account, &p.Revision, &p.Signal, &p.Payload, &p.appliedHost); err != nil {
			return nil, err
		}
		pending = append(pending, p)
	}
	return pending, rows.Err()
}

func RetryProjection(ctx context.Context, db *sql.DB, p RoomProjection, host string) error {
	_, err := db.ExecContext(ctx, `UPDATE player_formation_room_projections SET retry_after=clock_timestamp()+interval '1 second'
		WHERE room_id=$1 AND account_id=$2 AND revision=$3 AND applied_host IS DISTINCT FROM $4
		AND applied_host IS NOT DISTINCT FROM $5`, p.Room, p.Account, p.Revision, host, p.appliedHost)
	return err
}

func PruneProjections(ctx context.Context, db *sql.DB, rooms []string) error {
	_, err := db.ExecContext(ctx, `DELETE FROM player_formation_room_projections p
		WHERE p.updated_at<statement_timestamp()-interval '1 day' AND NOT(p.room_id=ANY(COALESCE($1::varchar[],'{}')))
		AND NOT EXISTS(SELECT 1 FROM hosted_rooms r WHERE r.id=p.room_id)`, rooms)
	return err
}
