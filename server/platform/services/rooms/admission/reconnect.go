package admission

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// ReleaseAtCheckpointBoundary records an in-memory departure under the exact
// live room authority and fences earlier snapshots in the same write. It is
// safe when the durable seat is already gone.
func (r Seats) ReleaseAtCheckpointBoundary(ctx context.Context, authority HostAuthority, room, character string, firstValidTick uint64) error {
	var active bool
	err := r.db.QueryRowContext(ctx, `WITH live_host AS MATERIALIZED (
		SELECT id FROM room_hosts WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp() FOR SHARE
	), authority AS MATERIALIZED (
		SELECT r.id FROM live_host h JOIN hosted_rooms r ON r.host_id = h.id
		WHERE r.id = $1 AND r.recovery_ready FOR UPDATE OF r
	), released AS (
		DELETE FROM hosted_seats s USING authority a WHERE s.room_id = a.id AND s.character_id = $4 RETURNING s.room_id
	), fenced AS (
		UPDATE hosted_rooms r SET checkpoint_min_tick = GREATEST(r.checkpoint_min_tick, $5)
		FROM released s WHERE r.id = s.room_id AND r.checkpoint_enabled
	) SELECT EXISTS (SELECT 1 FROM authority)`,
		room, authority.HostID, authority.Incarnation, character, firstValidTick).Scan(&active)
	if err == nil && !active {
		return directory.ErrUnavailable
	}
	return err
}
