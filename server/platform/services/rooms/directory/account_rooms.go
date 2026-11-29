package directory

import (
	"context"
	"database/sql"
)

const accountRoomFootprint = `r.owner_id = $1 OR r.world_id IN (SELECT id FROM world_states WHERE owner_id = $1)
	OR EXISTS (SELECT 1 FROM hosted_seats seat
	JOIN characters c ON c.id = seat.character_id WHERE seat.room_id = r.id AND c.account_id = $1)`

// HasAccountPlacementsTx checks persisted rooms even while an expired lease
// awaits collection. A renewing host can still hold the authority row.
func HasAccountPlacementsTx(ctx context.Context, tx *sql.Tx, account string) (bool, error) {
	var present bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_rooms r WHERE `+accountRoomFootprint+`)`, account).Scan(&present)
	return present, err
}

// DeleteExpiredAccountPlacementsTx clears rooms owned or held by a deleting
// account only after their live host has lost authority.
func DeleteExpiredAccountPlacementsTx(ctx context.Context, tx *sql.Tx, account string) error {
	result, err := tx.ExecContext(ctx, `WITH expired AS (
		SELECT h.id FROM room_hosts h WHERE h.lease_until <= clock_timestamp() AND EXISTS (
			SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND (`+accountRoomFootprint+`))
		ORDER BY h.id FOR UPDATE SKIP LOCKED
	) DELETE FROM hosted_rooms r USING expired h WHERE r.host_id = h.id AND (`+accountRoomFootprint+`)`, account)
	return markHostChange(ctx, tx, result, err)
}

func (r Repository) AccountRoomHosts(ctx context.Context, account string) ([]Node, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT h.id, h.api_origin FROM room_hosts h WHERE h.lease_until > clock_timestamp()
		AND EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND (`+accountRoomFootprint+`)) ORDER BY h.id`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hosts []Node
	for rows.Next() {
		var host Node
		if err := rows.Scan(&host.ID, &host.API); err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, rows.Err()
}
