package backend

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// PersonalResultSource gives a background transaction the same room and host
// identity that accepted the combat result. It contains no player credential.
type PersonalResultSource struct {
	World       string `json:"world"`
	Room        string `json:"room"`
	Mode        string `json:"mode"`
	Host        string `json:"host"`
	Incarnation string `json:"incarnation,omitempty"`
	Recoverable bool   `json:"recoverable,omitempty"`
}

func (p PersonalRoom) ResultSource() PersonalResultSource {
	source := PersonalResultSource{World: p.WorldID, Room: p.RoomID, Mode: p.Mode, Host: p.rooms.node.ID,
		Recoverable: p.RecoveryEnabled}
	if p.rooms.directory != nil {
		source.Incarnation = p.rooms.directory.incarnation
	}
	return source
}

func (s PersonalResultSource) Valid() bool {
	return ValidKey(s.World, 64) && ValidKey(s.Room, 64) && ValidKey(s.Mode, 64) && ValidKey(s.Host, 64) &&
		(s.Incarnation == "" && !s.Recoverable || ValidKey(s.Incarnation, 64))
}

// Lock checks whether this journal entry still belongs to the live room.
// Keep the host and room locked until its world, rewards and checkpoint fence
// commit. Once another incarnation takes over, it owns any unsettled combat.
func (s PersonalResultSource) Lock(ctx context.Context, tx *sql.Tx) (bool, error) {
	if s.Incarnation == "" {
		return true, nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2
		AND lease_until > clock_timestamp() FOR SHARE`, s.Host, s.Incarnation).Scan(&id)
	if err != nil {
		return false, optionalPersonalResultRow(err)
	}
	err = tx.QueryRowContext(ctx, `SELECT id FROM hosted_rooms WHERE id = $1 AND host_id = $2 AND world_id = $3
		AND mode_key = $4 AND recovery_ready AND checkpoint_enabled = $5 FOR NO KEY UPDATE`,
		s.Room, s.Host, s.World, s.Mode, s.Recoverable).Scan(&id)
	return err == nil, optionalPersonalResultRow(err)
}

func optionalPersonalResultRow(err error) error {
	if IsMissing(err) {
		return nil
	}
	return err
}

// FenceCheckpoint excludes images from before a successfully settled result.
// The same transaction that writes the outcome must advance this boundary.
func (s PersonalResultSource) FenceCheckpoint(ctx context.Context, tx *sql.Tx, tick netcode.Tick) error {
	if !s.Recoverable {
		return nil
	}
	changed, err := tx.ExecContext(ctx, `UPDATE hosted_rooms SET checkpoint_min_tick = GREATEST(checkpoint_min_tick, $2)
		WHERE id = $1 AND checkpoint_enabled`, s.Room, tick)
	return requireRecoveryRow(changed, err)
}

// SignalPersonalResult routes a delivery decision only to the accepting local
// room incarnation. A recovered or replacement source starts from its image.
func (r *Rooms) SignalPersonalResult(ctx context.Context, source PersonalResultSource, epoch uint64, name string, payload []byte) error {
	if r.node.ID != source.Host || r.directory != nil && r.directory.incarnation != source.Incarnation || !r.LeaseActive() {
		return nil
	}
	room, found := r.localRoom(source.Room)
	if !found || room.Epoch() != epoch {
		return nil
	}
	_, err := room.Signal(ctx, name, payload)
	if errors.Is(err, netcode.ErrRoomClosed) {
		return nil
	}
	return err
}

// validateCheckpointPlacement runs after locking the authority room (and the
// source or destination host). The world lock orders its revision with world
// writes and closes the race with visitor revocation at the takeover boundary.
func validateCheckpointPlacement(ctx context.Context, tx *sql.Tx, world, owner, mode string,
	identity netcode.RecoveryCheckpointIdentity) ([]recoverySeatAccess, error) {
	if world != "" {
		var revision uint64
		if err := tx.QueryRowContext(ctx, `SELECT revision FROM world_states WHERE id = $1 AND owner_id = $2 AND mode_key = $3
			AND personal AND format_version = 1 FOR SHARE`, world, owner, mode).Scan(&revision); err != nil {
			if IsMissing(err) {
				return nil, ErrConflict
			}
			return nil, err
		}
		if identity.WorldRevision != revision || revision == 0 {
			return nil, ErrConflict
		}
		var movable bool
		if err := tx.QueryRowContext(ctx, `SELECT `+roomdirectory.CheckpointRootCanMove+` FROM hosted_rooms r WHERE r.id = $1`,
			identity.Room).Scan(&movable); err != nil {
			return nil, err
		}
		if !movable {
			return nil, ErrConflict
		}
	}
	seats, err := readCheckpointSeats(ctx, tx, identity.Room, identity.Principals)
	if err != nil || world == "" {
		return seats, err
	}
	for _, seat := range seats {
		var character string
		err := tx.QueryRowContext(ctx, `SELECT m.character_id FROM personal_world_memberships m WHERE m.character_id = $1
			AND m.world_id = $2 AND m.room_id = $3 AND m.session_id = $4 AND m.token <> ''
			AND ($5 = $6 OR EXISTS (SELECT 1 FROM personal_world_visitors v WHERE v.world_id = $2 AND v.account_id = $5))
			FOR SHARE OF m`, seat.id, world, identity.Room, seat.session, seat.owner, owner).Scan(&character)
		if IsMissing(err) {
			return nil, ErrForbidden
		}
		if err != nil {
			return nil, err
		}
	}
	return seats, nil
}

func attachRecoveredWorldSeats(ctx context.Context, tx *sql.Tx, room, world, host, incarnation string, principals []string) error {
	result, err := tx.ExecContext(ctx, `UPDATE personal_world_memberships SET host_id = $1, host_incarnation = $2,
		updated_at = statement_timestamp() WHERE room_id = $3 AND world_id = $4 AND character_id = ANY($5::varchar[])`,
		host, incarnation, room, world, principals)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != int64(len(principals)) {
		return ErrConflict
	}
	// Occupied or transferring linked rooms were rejected while staging. Idle
	// links belong to the old runtime and can be recreated on their next visit.
	_, err = tx.ExecContext(ctx, `DELETE FROM hosted_rooms WHERE parent_room_id = $1 AND world_id = $2`, room, world)
	return err
}
