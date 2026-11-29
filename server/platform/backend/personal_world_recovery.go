package backend

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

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

type PersonalResultAuthority uint8

const (
	PersonalResultFenced PersonalResultAuthority = iota
	PersonalResultLive
	PersonalResultRetired
)

// Lock authorizes the effect at the current host or at the final published
// tick of an intentionally retired room. The live path keeps host and room
// locked until the result and its checkpoint fence commit.
func (s PersonalResultSource) Lock(ctx context.Context, tx *sql.Tx, epoch uint64, tick netcode.Tick) (PersonalResultAuthority, error) {
	var id string
	if s.Incarnation != "" {
		err := tx.QueryRowContext(ctx, `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2
		AND lease_until > clock_timestamp() FOR SHARE`, s.Host, s.Incarnation).Scan(&id)
		if err == nil {
			err = tx.QueryRowContext(ctx, `SELECT id FROM hosted_rooms WHERE id = $1 AND host_id = $2 AND world_id = $3
			AND mode_key = $4 AND recovery_ready AND checkpoint_enabled = $5 FOR NO KEY UPDATE`,
				s.Room, s.Host, s.World, s.Mode, s.Recoverable).Scan(&id)
			if err == nil {
				return PersonalResultLive, nil
			}
		}
		if !IsMissing(err) {
			return PersonalResultFenced, err
		}
	}
	// Reopening and settled results both lock the personal world. Check a
	// retired or local source after taking that lock so a late journal cannot
	// publish an outcome that the new room already decided to replay.
	err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id = $1 AND personal FOR UPDATE`, s.World).Scan(&id)
	if IsMissing(err) {
		return PersonalResultFenced, nil
	}
	if err != nil {
		return PersonalResultFenced, err
	}
	var allowed bool
	err = tx.QueryRowContext(ctx, `SELECT world_id = $2 AND mode_key = $3 AND host_id = $4 AND holder_incarnation = $5
		AND room_epoch = $6::numeric AND through_tick >= $7 AND NOT ($7::bigint = ANY(abandoned_ordered_ticks))
		FROM room_result_retirements WHERE room_id = $1`,
		s.Room, s.World, s.Mode, s.Host, s.Incarnation, strconv.FormatUint(epoch, 10), tick).Scan(&allowed)
	if IsMissing(err) {
		if s.Incarnation == "" {
			return PersonalResultLive, nil
		}
		return PersonalResultFenced, nil
	}
	if err != nil || !allowed {
		return PersonalResultFenced, err
	}
	return PersonalResultRetired, nil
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

// FinishOrderedResult records a durable decision that must precede reopening
// the same personal map. Update the receipt and retired backlog atomically
// with the gameplay commit, regardless of the journal acknowledgement timing.
func (s PersonalResultSource) FinishOrderedResult(ctx context.Context, tx *sql.Tx, tick netcode.Tick) error {
	_, err := tx.ExecContext(ctx, `WITH recorded AS (
		INSERT INTO room_ordered_result_receipts (room_id, holder_incarnation, tick, world_id)
		VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING
	) UPDATE room_result_retirements SET pending_ordered_ticks = array_remove(pending_ordered_ticks, $3::bigint)
		WHERE room_id = $1 AND holder_incarnation = $2 AND $3::bigint = ANY(pending_ordered_ticks)`,
		s.Room, s.Incarnation, tick, s.World)
	return err
}

type personalResultReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func waitForRetiredResults(ctx context.Context, db personalResultReader, world, mode string) error {
	var settling bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_result_retirements
		WHERE world_id = $1 AND mode_key = $2 AND cardinality(pending_ordered_ticks) > 0)`, world, mode).Scan(&settling)
	if err == nil && settling {
		return errPersonalWorldRecovering
	}
	return err
}

// resolveRetiredResults gives the old journal its retry window. After that,
// a new authority may replay the unresolved encounters from saved state.
// Keep the exact abandoned ticks to fence any late recovery of the old disk.
func resolveRetiredResults(ctx context.Context, tx *sql.Tx, world, mode string) error {
	if err := waitForRetiredResults(ctx, tx, world, mode); !errors.Is(err, errPersonalWorldRecovering) {
		return err
	}
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id = $1 AND personal FOR UPDATE`, world).Scan(&id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE room_result_retirements SET
		abandoned_ordered_ticks = pending_ordered_ticks, pending_ordered_ticks = '{}', abandoned_at = clock_timestamp()
		WHERE world_id = $1 AND mode_key = $2 AND retry_until <= clock_timestamp() AND cardinality(pending_ordered_ticks) > 0`,
		world, mode); err != nil {
		return err
	}
	return waitForRetiredResults(ctx, tx, world, mode)
}

func resultTicks(through netcode.Tick, ordered []netcode.Tick) []int64 {
	ticks := make([]int64, 0, len(ordered))
	for _, tick := range ordered {
		if tick > 0 && tick <= through {
			ticks = append(ticks, int64(tick))
		}
	}
	return ticks
}

func (s *Store) retireLocalResults(ctx context.Context, source PersonalResultSource, epoch uint64, through netcode.Tick, ordered []netcode.Tick) error {
	ticks := resultTicks(through, ordered)
	if len(ticks) == 0 {
		return nil
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		// Local result transactions lock the personal world while committing.
		var world string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id = $1 AND personal FOR UPDATE`, source.World).Scan(&world); err != nil {
			if IsMissing(err) {
				return struct{}{}, nil
			}
			return struct{}{}, err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO room_result_retirements
			(room_id, world_id, mode_key, host_id, holder_incarnation, room_epoch, through_tick, pending_ordered_ticks)
			SELECT $1::varchar, $2, $3, $4, '', $5::numeric, $6,
			ARRAY(SELECT DISTINCT p.tick FROM unnest($7::bigint[]) p(tick) WHERE NOT EXISTS (
				SELECT 1 FROM room_ordered_result_receipts o WHERE o.room_id = $1::varchar AND o.holder_incarnation = '' AND o.tick = p.tick))
			ON CONFLICT DO NOTHING`, source.Room, world, source.Mode, source.Host, strconv.FormatUint(epoch, 10), through, ticks)
		return struct{}{}, err
	})
	return err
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
