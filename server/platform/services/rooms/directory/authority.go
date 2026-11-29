package directory

import (
	"context"
	"database/sql"
)

// PersonalCheckpointSeat correlates a durable seat to its current private
// world visit. Callers use r for the room, s for its hosted seat, and c for the
// character. During staging the visit still points to the former host.
const PersonalCheckpointSeat = `EXISTS (SELECT 1 FROM personal_world_memberships m
	WHERE m.world_id = r.world_id AND m.room_id = r.id AND m.character_id = s.character_id
	AND m.session_id = s.access_session_id AND m.token <> '' AND (r.owner_id = c.account_id
	OR EXISTS (SELECT 1 FROM personal_world_visitors v WHERE v.world_id = r.world_id AND v.account_id = c.account_id)))`

// CheckpointRootCanMove leaves occupied child rooms and in-flight passages
// to the durable reopening path. The root is the surrounding query's r row.
const CheckpointRootCanMove = `NOT EXISTS (SELECT 1 FROM hosted_rooms child JOIN hosted_seats held ON held.room_id = child.id WHERE child.parent_room_id = r.id)
	AND NOT EXISTS (SELECT 1 FROM room_passages p WHERE (p.source_room = r.id OR p.target_room = r.id)
		AND p.committed_at IS NULL AND p.reservation_expires > clock_timestamp())`

// CheckpointWorldBoundary holds personal rooms only while the world and its
// seats still match the checkpoint.
const CheckpointWorldBoundary = `(r.world_id IS NULL OR (
	EXISTS (SELECT 1 FROM world_states w WHERE w.id = r.world_id AND w.personal AND w.owner_id = r.owner_id
		AND w.mode_key = r.mode_key AND w.revision = cp.world_revision)
	AND ` + CheckpointRootCanMove + `
	AND cp.principals = ARRAY(SELECT s.character_id FROM hosted_seats s WHERE s.room_id = r.id ORDER BY s.character_id)
	AND NOT EXISTS (SELECT 1 FROM hosted_seats s JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		LEFT JOIN auth_sessions login ON login.id = s.access_session_id AND login.account_id = a.id AND login.scope = 'game'
		WHERE s.room_id = r.id AND (a.room_access_generation <> s.access_generation OR a.deletion_requested_at IS NOT NULL
		OR a.banned_until > clock_timestamp() OR login.id IS NULL OR login.revoked_at IS NOT NULL OR login.room_access_revoked
		OR NOT ` + PersonalCheckpointSeat + `))))`

// Retain just enough directory state to recover room and seat ownership after
// lease expiry. A staged room keeps its checkpoint under the new incarnation.
const RoomRetainsCheckpoint = `EXISTS (SELECT 1 FROM hosted_room_checkpoints cp
	WHERE cp.room_id = r.id AND cp.tick >= r.checkpoint_min_tick AND cp.holder_incarnation = h.incarnation
	AND cp.recover_until > clock_timestamp() AND ` + CheckpointWorldBoundary + `)`

// LockHosts reads the IDs selected by the caller's locking query.
func LockHosts(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var locked []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		locked = append(locked, id)
	}
	return locked, rows.Err()
}
