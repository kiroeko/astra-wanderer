package directory

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// PublishRoomTx adds one guarded durable room projection. Admission may lock
// the mode gate in the same transaction after this call.
func PublishRoomTx(ctx context.Context, tx *sql.Tx, host, incarnation string, view RoomView, requestID, joinFilterKey string,
	checkpointEnabled, matchRoom bool, maxRootRooms int) error {
	data, err := json.Marshal(view)
	if err != nil {
		return err
	}
	var original any
	if requestID != "" {
		request, err := json.Marshal(view.CreateRoom)
		if err != nil {
			return err
		}
		original = string(request)
	}
	if joinFilterKey != "" {
		var token string
		err := tx.QueryRowContext(ctx, `SELECT token FROM room_join_claims WHERE filter_key = $1
			AND token = $2 AND expires_at > clock_timestamp() FOR UPDATE`, joinFilterKey, requestID).Scan(&token)
		if isMissing(err) {
			err = ErrUnavailable
		}
		if err != nil {
			return err
		}
	}
	var lockedHosts []string
	conflictKey := requestID != "" || view.WorldID != ""
	if conflictKey {
		// Lock the destination and any conflicting owner/world placement in host ID
		// order. A lease renewal already in flight must resolve before pruning.
		locked, err := lockConflictingHosts(ctx, tx, host, view.Owner, requestID, view.WorldID)
		if err != nil {
			return err
		}
		lockedHosts = locked
	}
	var acceptsRooms, placementPaused, loadHigh bool
	if err := tx.QueryRowContext(ctx, `SELECT accepts_rooms, placement_paused, load_high FROM room_hosts
		WHERE id = $1 AND incarnation = $2 AND role <> 'matchmaker' AND lease_until > clock_timestamp() FOR UPDATE`,
		host, incarnation).Scan(&acceptsRooms, &placementPaused, &loadHigh); err != nil {
		if isMissing(err) {
			return ErrUnavailable
		}
		return err
	}
	if view.ParentRoom == "" && (!acceptsRooms || placementPaused || loadHigh) {
		return netcode.ErrRoomLocked
	}
	var owner string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL FOR UPDATE`, view.Owner).Scan(&owner); err != nil {
		if isMissing(err) {
			return ErrForbidden
		}
		return err
	}
	if conflictKey {
		if err := pruneConflictingRooms(ctx, tx, lockedHosts, view.Owner, requestID, view.WorldID); err != nil {
			return err
		}
	}
	if view.Personal && view.WorldID != "" {
		if err := ResolveRetiredResultsTx(ctx, tx, view.WorldID, view.Mode); err != nil {
			return err
		}
	}
	if view.ParentRoom == "" {
		rooms, err := countRootRooms(ctx, tx, view.Owner)
		if err != nil {
			return err
		}
		if rooms >= maxRootRooms {
			return netcode.ErrRoomBusy
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO hosted_rooms (id, host_id, owner_id, mode_key, parent_room_id, world_id,
		request_id, create_request, unlisted, snapshot, checkpoint_enabled, match_room)
		SELECT $1, h.id, $3, $4, NULLIF($5, ''), NULLIF($6, ''), NULLIF($7, ''), $8::jsonb, $9, $10::jsonb, $13, $14
		FROM room_hosts h WHERE h.id = $2 AND h.incarnation = $11 AND h.lease_until > clock_timestamp()
		AND ($12 = '' OR EXISTS (
			SELECT 1 FROM room_join_claims WHERE filter_key = $12 AND token = $7 AND expires_at > clock_timestamp()
		)) AND ($5 = '' OR EXISTS (
			SELECT 1 FROM hosted_rooms p WHERE p.id = $5 AND p.host_id = h.id AND p.recovery_ready
			AND ($6 = '' OR p.world_id = $6)
		))`, view.ID, host, view.Owner, view.Mode,
		view.ParentRoom, view.WorldID, requestID, original, view.Unlisted, string(data), incarnation, joinFilterKey,
		checkpointEnabled, matchRoom)
	if err != nil {
		return duplicateRecord(err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrUnavailable
	}
	if view.ParentRoom == "" && !view.Unlisted {
		if err := MarkModeChanged(ctx, tx, view.Mode); err != nil {
			return err
		}
	}
	return nil
}

// RoomPublicationTx resolves an uncertain commit for this generated room ID.
// Lock the incarnation before taking the statement snapshot of its rooms.
func RoomPublicationTx(ctx context.Context, tx *sql.Tx, host, incarnation, room string) (bool, error) {
	if err := lockRecoveryHost(ctx, tx, host, incarnation, false); err != nil {
		if err == ErrUnavailable {
			return false, nil
		}
		return false, err
	}
	var ready bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE r.id = $1 AND r.host_id = $2 AND h.incarnation = $3 AND r.recovery_ready
		AND h.lease_until > clock_timestamp())`, room, host, incarnation).Scan(&ready)
	return ready, err
}
