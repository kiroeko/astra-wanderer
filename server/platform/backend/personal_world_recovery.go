package backend

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// CommitRecoveryResult gives the durable gameplay write and its recovery fence
// a single transaction. The world and room remain playable when the exact image
// cannot be retained. A previously captured image then cannot replay the result.
func (p PersonalRoom) CommitRecoveryResult(ctx context.Context, batch netcode.RoomEvents, write func(*sql.Tx) error) error {
	if !p.RecoveryEnabled || p.rooms == nil || p.rooms.directory == nil || p.Store == nil ||
		batch.Room != p.RoomID || batch.Tick == 0 || write == nil {
		return ErrInvalid
	}
	d := p.rooms.directory
	boundary, err := batch.ResultCheckpoint()
	var image roomCheckpointImage
	if err == nil {
		image, err = checkRoomCheckpoint(boundary.Data)
		if err != nil || boundary.Authority != d.incarnation || image.Room != batch.Room || image.Epoch != batch.Epoch ||
			image.Tick != batch.Tick || image.Ruleset != d.recoveryModes[p.Mode] {
			return ErrInvalid
		}
	} else if !errors.Is(err, netcode.ErrRoomRecoveryPending) && !errors.Is(err, netcode.ErrRoomCheckpointBudget) {
		return err
	}
	return CommitIdempotent(ctx, DefaultRewardCommitTimeout, func(ctx context.Context) error {
		_, err := InTx(ctx, p.Store, func(tx *sql.Tx) (struct{}, error) {
			owner, err := p.fence(ctx, tx, true)
			if err != nil {
				return struct{}{}, err
			}
			if err := write(tx); err != nil {
				return struct{}{}, err
			}
			if image.data != nil {
				_, err := validateCheckpointPlacement(ctx, tx, p.WorldID, owner, p.Mode, image.RecoveryCheckpointIdentity)
				if err == nil {
					return struct{}{}, saveRoomCheckpoint(ctx, tx, image, d.node.ID, d.incarnation)
				}
				if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrUnauthorized) {
					return struct{}{}, err
				}
			}
			changed, err := tx.ExecContext(ctx, `UPDATE hosted_rooms SET checkpoint_min_tick = GREATEST(checkpoint_min_tick, $2)
				WHERE id = $1 AND checkpoint_enabled`, p.RoomID, batch.Tick)
			return struct{}{}, requireRecoveryRow(changed, err)
		})
		return err
	})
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
