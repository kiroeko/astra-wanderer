package directory

import (
	"context"
	"database/sql"
	"encoding/json"
)

const Topic = "rooms"

type Occupancy struct {
	Accepting          bool `json:"accepting"`
	Capacity           int  `json:"capacity"`
	Connected          int  `json:"connected"`
	Reconnecting       int  `json:"reconnecting"`
	Reserved           int  `json:"reserved"`
	ReservationSeconds int  `json:"reservation_seconds"`
}

func RoomOccupancy(view RoomView) Occupancy {
	return Occupancy{
		Accepting: view.Accepting, Capacity: view.Capacity, Connected: view.Connected,
		Reconnecting: view.Reconnecting, Reserved: view.Reserved, ReservationSeconds: view.ReservationSeconds,
	}
}

type statementWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// PatchOccupancy advances the simulation fields and discovery projection together.
func PatchOccupancy(ctx context.Context, writer statementWriter, host, incarnation string, patches map[string]Occupancy) error {
	return PatchOccupancyForControl(ctx, writer, host, incarnation, patches, "")
}

// PatchOccupancyForControl publishes the admitted operator operation's policy.
// Other occupancy writes only publish live counts while its receipt is pending.
func PatchOccupancyForControl(ctx context.Context, writer statementWriter, host, incarnation string, patches map[string]Occupancy, operation string) error {
	if len(patches) == 0 {
		return nil
	}
	// Refresh views may predate a listing update. Only write fields that the
	// simulation produces so a stale view cannot restore old discovery data.
	data, err := json.Marshal(patches)
	if err != nil {
		return err
	}
	// Lock dirty or unpublished rooms and skip concurrent edits. Discovery and
	// occupancy advance together with a single wakeup. The authoritative room
	// row and its foreign key keep a closed room from being republished.
	_, err = writer.ExecContext(ctx, `WITH patches AS MATERIALIZED (
		SELECT p.key, CASE WHEN EXISTS (
			SELECT 1 FROM room_control_operations op WHERE op.room_id = p.key AND op.authority = $3
			AND op.control_kind = 'admission' AND op.applied_room IS NULL AND op.operation_id <> $5
		) THEN p.value - 'accepting' - 'capacity' - 'reservation_seconds' ELSE p.value END AS value
		FROM jsonb_each($1::jsonb) p
	), candidates AS MATERIALIZED (
		SELECT candidate.id, candidate.unpublished, candidate.dirty, p.value
		FROM patches p
		CROSS JOIN LATERAL (
			SELECT r.id, (r.parent_room_id IS NULL AND l.room_id IS NULL) AS unpublished,
				NOT r.snapshot @> p.value AS dirty
			FROM hosted_rooms r LEFT JOIN room_listings l ON l.room_id = r.id
			WHERE r.id = p.key AND r.host_id = $2 AND r.recovery_ready
			AND (NOT r.snapshot @> p.value OR (r.parent_room_id IS NULL AND l.room_id IS NULL))
			FOR NO KEY UPDATE OF r SKIP LOCKED
		) candidate
		WHERE EXISTS (
			SELECT 1 FROM room_hosts h WHERE h.id = $2 AND h.incarnation = $3 AND h.lease_until > clock_timestamp()
		)
	), changed AS (
		UPDATE hosted_rooms r SET snapshot = r.snapshot || p.value
		FROM candidates p WHERE r.id = p.id AND p.dirty
		RETURNING 1
	), published AS (
		INSERT INTO room_listings (room_id)
		SELECT id FROM candidates WHERE unpublished
		ON CONFLICT (room_id) DO NOTHING
		RETURNING 1
	)
	INSERT INTO live_topics (topic)
	SELECT $4 WHERE EXISTS (SELECT 1 FROM changed) OR EXISTS (SELECT 1 FROM published)
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`,
		string(data), host, incarnation, Topic, operation)
	return err
}
