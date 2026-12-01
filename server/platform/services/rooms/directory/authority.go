package directory

import (
	"context"
	"database/sql"
)

// The visit still points to the former host during staging.
const personalCheckpointSeat = `EXISTS (SELECT 1 FROM personal_world_memberships m
	JOIN world_states w ON w.id=m.world_id
	WHERE m.world_id = r.world_id AND m.room_id = r.id AND m.character_id = s.character_id
	AND m.session_id = s.access_session_id AND m.token <> '' AND (r.owner_id = c.account_id
	OR (w.visits_open AND (m.visit_approved_until IS NOT NULL OR EXISTS (
		SELECT 1 FROM personal_world_visitors v WHERE v.world_id = r.world_id AND v.account_id = c.account_id)))))`

// Occupied child rooms and passages use the durable reopening path.
const checkpointRootCanMove = `NOT EXISTS (SELECT 1 FROM hosted_rooms child JOIN hosted_seats held ON held.room_id = child.id WHERE child.parent_room_id = r.id)
	AND NOT EXISTS (SELECT 1 FROM room_passages p WHERE (p.source_room = r.id OR p.target_room = r.id)
		AND p.committed_at IS NULL AND p.reservation_expires > clock_timestamp())`

// checkpointWorldBoundary holds personal rooms only while the world and its
// seats still match the checkpoint.
const checkpointWorldBoundary = `(r.world_id IS NULL OR (
	EXISTS (SELECT 1 FROM world_states w WHERE w.id = r.world_id AND w.personal AND w.owner_id = r.owner_id
		AND w.mode_key = r.mode_key AND w.revision = cp.world_revision AND w.retired_at IS NULL)
	AND ` + checkpointRootCanMove + `
	AND cp.principals = ARRAY(SELECT s.character_id FROM hosted_seats s WHERE s.room_id = r.id ORDER BY s.character_id)
	AND NOT EXISTS (SELECT 1 FROM hosted_seats s JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		LEFT JOIN auth_sessions login ON login.id = s.access_session_id AND login.account_id = a.id AND login.scope = 'game'
		WHERE s.room_id = r.id AND (a.room_access_generation <> s.access_generation OR a.deletion_requested_at IS NOT NULL
		OR a.banned_until > clock_timestamp() OR login.id IS NULL OR login.revoked_at IS NOT NULL OR login.room_access_revoked
		OR NOT ` + personalCheckpointSeat + `))))`

// Retain just enough directory state to recover room and seat ownership after
// lease expiry. A staged room keeps its checkpoint under the new incarnation.
const roomRetainsCheckpoint = `EXISTS (SELECT 1 FROM hosted_room_checkpoints cp
	WHERE cp.room_id = r.id AND cp.tick >= r.checkpoint_min_tick AND cp.holder_incarnation = h.incarnation
	AND cp.recover_until > clock_timestamp() AND ` + checkpointWorldBoundary + `)`

const hostRetainsCheckpoints = `EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND ` + roomRetainsCheckpoint + `)`

func lockHosts(ctx context.Context, tx *sql.Tx, query string, args ...any) ([]string, error) {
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

func countRootRooms(ctx context.Context, tx *sql.Tx, owner string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, "SELECT COUNT(*)"+liveRoom+" AND r.owner_id = $1 AND r.parent_room_id IS NULL", owner).Scan(&count)
	return count, err
}

func HasLiveAuthorityTx(ctx context.Context, tx *sql.Tx, room, incarnation string) (bool, error) {
	var live bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1"+liveRoom+" AND r.id = $1 AND h.incarnation = $2)", room, incarnation).Scan(&live)
	return live, err
}

// Only the affected room row is held during a control write. Lease/authority
// is also checked in the actual projection statement.
func LockControlledRoomTx(ctx context.Context, tx *sql.Tx, room, host, incarnation string) error {
	var current string
	// Lock the room first, then use a new statement snapshot to check
	// the lease in case the lock waited beyond the authority deadline.
	err := tx.QueryRowContext(ctx, `SELECT id FROM hosted_rooms
		WHERE id = $1 AND host_id = $2 AND recovery_ready FOR UPDATE`, room, host).Scan(&current)
	if err == nil {
		err = tx.QueryRowContext(ctx, `SELECT id FROM room_hosts
			WHERE id = $1 AND incarnation = $2 AND lease_until > clock_timestamp()`, host, incarnation).Scan(&current)
	}
	if isMissing(err) {
		return ErrUnavailable
	}
	return err
}
