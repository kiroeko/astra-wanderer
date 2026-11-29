package directory

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

var ErrWorldSettling = errors.New("personal world results are settling")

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

func (s PersonalResultSource) Valid() bool {
	return keys.Valid(s.World, 64) && keys.Valid(s.Room, 64) && keys.Valid(s.Mode, 64) && keys.Valid(s.Host, 64) &&
		(s.Incarnation == "" && !s.Recoverable || keys.Valid(s.Incarnation, 64))
}

type PersonalResultAuthority uint8

const (
	PersonalResultFenced PersonalResultAuthority = iota
	PersonalResultLive
	PersonalResultRetired
)

// SettleTx authorizes the result and locks its world before running apply.
// apply reports whether it wrote effects that exclude earlier checkpoints.
// An ordered rejection still releases the retirement barrier. The caller
// rolls back on error and uses its game receipt when replaying an outcome.
func (s PersonalResultSource) SettleTx(ctx context.Context, tx *sql.Tx, epoch uint64, tick netcode.Tick, ordered bool,
	apply func(worlds.Snapshot) (bool, error)) (PersonalResultAuthority, error) {
	if !s.Valid() || epoch == 0 || tick == 0 || apply == nil {
		return PersonalResultFenced, ErrInvalid
	}
	// Bound the time spent holding the authority locks if the world is busy.
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '250ms'`); err != nil {
		return PersonalResultFenced, err
	}
	authority, err := s.lock(ctx, tx, epoch, tick)
	if err != nil || authority == PersonalResultFenced {
		return authority, err
	}
	saved, err := worlds.LockPersonalTx(ctx, tx, s.World)
	if isMissing(err) {
		return PersonalResultFenced, nil
	}
	if err != nil {
		return authority, err
	}
	applied, err := apply(saved)
	if err != nil {
		return authority, err
	}
	if applied && authority == PersonalResultLive && s.Recoverable {
		if err := advanceCheckpointFence(ctx, tx, s.Room, tick); err != nil {
			return authority, err
		}
	}
	if ordered {
		err = s.finishOrderedResult(ctx, tx, tick)
	}
	return authority, err
}

// lock authorizes the effect at the current host or at the final published
// tick of an intentionally retired room. The live path keeps host and room
// locked until the result and its checkpoint fence commit.
func (s PersonalResultSource) lock(ctx context.Context, tx *sql.Tx, epoch uint64, tick netcode.Tick) (PersonalResultAuthority, error) {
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
		if !isMissing(err) {
			return PersonalResultFenced, err
		}
	}
	// Reopening and settled results both lock the personal world. Check a
	// retired or local source after taking that lock so a late journal cannot
	// publish an outcome that the new room already decided to replay.
	err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id = $1 AND personal FOR UPDATE`, s.World).Scan(&id)
	if isMissing(err) {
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
	if isMissing(err) {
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

// finishOrderedResult records a durable decision that must precede reopening
// the same personal map. Update the receipt and retired backlog atomically
// with the gameplay commit, regardless of the journal acknowledgement timing.
func (s PersonalResultSource) finishOrderedResult(ctx context.Context, tx *sql.Tx, tick netcode.Tick) error {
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

func WaitForRetiredResults(ctx context.Context, db personalResultReader, world, mode string) error {
	var settling bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_result_retirements
		WHERE world_id = $1 AND mode_key = $2 AND cardinality(pending_ordered_ticks) > 0)`, world, mode).Scan(&settling)
	if err == nil && settling {
		return ErrWorldSettling
	}
	return err
}

// ResolveRetiredResultsTx gives the old journal its retry window. After that,
// a new authority may replay the unresolved encounters from saved state.
// Keep the exact abandoned ticks to fence any late recovery of the old disk.
func ResolveRetiredResultsTx(ctx context.Context, tx *sql.Tx, world, mode string) error {
	if err := WaitForRetiredResults(ctx, tx, world, mode); !errors.Is(err, ErrWorldSettling) {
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
	return WaitForRetiredResults(ctx, tx, world, mode)
}

// RetireLocalResultsTx preserves the ordered results of a stopped local room.
func RetireLocalResultsTx(ctx context.Context, tx *sql.Tx, source PersonalResultSource, epoch uint64, through netcode.Tick, ticks []int64) error {
	// Local result transactions lock the personal world while committing.
	var world string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id = $1 AND personal FOR UPDATE`, source.World).Scan(&world); err != nil {
		if isMissing(err) {
			return nil
		}
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO room_result_retirements
		(room_id, world_id, mode_key, host_id, holder_incarnation, room_epoch, through_tick, pending_ordered_ticks)
		SELECT $1::varchar, $2, $3, $4, '', $5::numeric, $6,
		ARRAY(SELECT DISTINCT p.tick FROM unnest($7::bigint[]) p(tick) WHERE NOT EXISTS (
			SELECT 1 FROM room_ordered_result_receipts o WHERE o.room_id = $1::varchar AND o.holder_incarnation = '' AND o.tick = p.tick))
		ON CONFLICT DO NOTHING`, source.Room, world, source.Mode, source.Host, strconv.FormatUint(epoch, 10), through, ticks)
	return err
}

// RemoveRoomTx retires the directory authority and any unfinished results.
func RemoveRoomTx(ctx context.Context, tx *sql.Tx, id, host, incarnation string, epoch uint64, through netcode.Tick, ticks []int64) error {
	// A publication that lost its commit response may still hold the host
	// lock. Wait before the deletion takes a new statement snapshot.
	if err := lockRecoveryHost(ctx, tx, host, incarnation, false); err != nil {
		if err == ErrUnavailable {
			return nil
		}
		return err
	}
	if len(ticks) > 0 {
		// Wait for the live result transaction before taking the removal
		// statement's snapshot of the ordered result receipts.
		var source string
		err := tx.QueryRowContext(ctx, `WITH authority AS MATERIALIZED (SELECT id FROM room_hosts
			WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp() FOR SHARE)
			SELECT r.id FROM hosted_rooms r JOIN authority h ON h.id = r.host_id WHERE r.id = $1 FOR UPDATE OF r`,
			id, host, incarnation).Scan(&source)
		if err != nil && !isMissing(err) {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `WITH source AS MATERIALIZED (
	SELECT id, incarnation FROM room_hosts WHERE id = $2 AND incarnation = $3 AND lease_until > clock_timestamp() FOR SHARE
	), removed AS (
	DELETE FROM hosted_rooms r USING source h WHERE h.id = r.host_id AND r.id = $1
	RETURNING r.id, r.world_id, r.mode_key, r.host_id, h.incarnation,
	(r.parent_room_id IS NULL AND NOT r.unlisted AND r.recovery_ready) AS public
	), retained AS (
	INSERT INTO room_result_retirements (room_id, world_id, mode_key, host_id, holder_incarnation, room_epoch, through_tick, pending_ordered_ticks)
	SELECT r.id, r.world_id, r.mode_key, r.host_id, r.incarnation, $5::numeric, $6::bigint,
	ARRAY(SELECT DISTINCT pending.tick FROM unnest($7::bigint[]) pending(tick)
		WHERE NOT EXISTS (SELECT 1 FROM room_ordered_result_receipts o
			WHERE o.room_id = r.id AND o.holder_incarnation = r.incarnation AND o.tick = pending.tick))
	FROM removed r WHERE r.world_id IS NOT NULL AND $6::bigint > 0
	) INSERT INTO live_topics (topic) SELECT $4 || mode_key FROM removed WHERE public
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, id, host, incarnation, ModeTopicPrefix,
		strconv.FormatUint(epoch, 10), through, ticks)
	return err
}
