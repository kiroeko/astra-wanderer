package directory

import (
	"context"
	"database/sql"
	"encoding/json"
)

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
	// occupancy advance together. Only affected public modes get a wakeup. The authoritative room
	// row and its foreign key keep a closed room from being republished.
	_, err = writer.ExecContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT candidate.id, candidate.unpublished, candidate.dirty, candidate.public, candidate.mode_key, p.value
		FROM jsonb_each($1::jsonb) p
		CROSS JOIN LATERAL (
			SELECT r.id, r.mode_key, (r.parent_room_id IS NULL AND NOT r.unlisted) AS public,
				(r.parent_room_id IS NULL AND l.room_id IS NULL) AS unpublished,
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
		RETURNING p.mode_key, p.public
	), published AS (
		INSERT INTO room_listings (room_id)
		SELECT id FROM candidates WHERE unpublished
		ON CONFLICT (room_id) DO NOTHING
		RETURNING room_id
	), modes AS (
		SELECT mode_key FROM changed WHERE public
		UNION SELECT p.mode_key FROM published l JOIN candidates p ON p.id = l.room_id WHERE p.public
	)
	INSERT INTO live_topics (topic)
	SELECT $4 || mode_key FROM modes ORDER BY mode_key
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`,
		string(data), host, incarnation, ModeTopicPrefix)
	return err
}
