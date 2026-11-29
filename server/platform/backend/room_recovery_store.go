package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const checkpointRecoveryWindow = 45 * time.Second
const checkpointMaximumLag = 5 * time.Second
const recoveryStageWindow = 2 * time.Second

// The checkpoint must be recent relative to the source's latest successful
// lease renewal. A destination which died before publication may relay the
// same explicitly staged image until its original retention expires.
const recentRecoveryImage = `cp.tick >= r.checkpoint_min_tick AND (NOT r.recovery_ready OR cp.recover_until >= h.lease_until + $2 * INTERVAL '1 second')
	AND ` + roomdirectory.CheckpointWorldBoundary

const checkpointLeaseLagSeconds = int64((checkpointRecoveryWindow - hostLease - checkpointMaximumLag) / time.Second)

const eligibleRecoverySource = `(h.lease_until <= clock_timestamp() OR
	(NOT r.recovery_ready AND r.recovery_claim_until <= clock_timestamp()))`

const hostRetainsCheckpoints = `EXISTS (SELECT 1 FROM hosted_rooms r WHERE r.host_id = h.id AND ` + roomdirectory.RoomRetainsCheckpoint + `)`

type retainedRoomCheckpoint struct {
	matchRoom                       bool
	room, mode, source, incarnation string
	fingerprint                     string
	data                            []byte
	digest                          [sha256.Size]byte
	view                            roomdirectory.RoomView
	requestKey                      string
	original                        roomdirectory.CreateRoom
	recoverUntil                    time.Time
}

type roomRecoveryClaim struct {
	room, token string
	fingerprint string
	digest      [sha256.Size]byte
}

type roomCheckpointImage struct {
	netcode.RecoveryCheckpointIdentity
	data   []byte
	digest [sha256.Size]byte
}

type roomRewardCheckpoint struct {
	image       roomCheckpointImage
	incarnation string
}

func (c roomRewardCheckpoint) write(ctx context.Context, tx *sql.Tx, mode string) error {
	var host string
	if err := tx.QueryRowContext(ctx, `SELECT host_id FROM hosted_rooms WHERE id = $1`, c.image.Room).Scan(&host); err != nil {
		return recoveryOwnershipError(err)
	}
	if err := lockRecoveryHost(ctx, tx, host, c.incarnation, true); err != nil {
		return err
	}
	var room string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM hosted_rooms WHERE id = $1 AND host_id = $2 AND mode_key = $3
		AND checkpoint_enabled AND recovery_ready FOR UPDATE`, c.image.Room, host, mode).Scan(&room); err != nil {
		return recoveryOwnershipError(err)
	}
	// Pending admissions and account changes continue to be resolved by the
	// room. The destination revalidates all present seats before it publishes.
	return saveRoomCheckpoint(ctx, tx, c.image, host, c.incarnation)
}

func checkRoomCheckpoint(data []byte) (roomCheckpointImage, error) {
	identity, err := netcode.InspectRecoveryCheckpoint(data)
	if err != nil || len(identity.Principals) == 0 {
		return roomCheckpointImage{}, ErrInvalid
	}
	return roomCheckpointImage{RecoveryCheckpointIdentity: identity, data: data, digest: sha256.Sum256(data)}, nil
}

// saveCheckpoint is a gated storage primitive. A coordinator must arrange the
// durable input/result boundary before enabling periodic capture in production.
func (d *roomDirectory) saveCheckpoint(ctx context.Context, data []byte) error {
	image, err := checkRoomCheckpoint(data)
	if err != nil {
		return err
	}
	_, err = InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		if err := lockRecoveryHost(ctx, tx, d.node.ID, d.incarnation, true); err != nil {
			return struct{}{}, err
		}
		var mode, world, owner string
		if err := tx.QueryRowContext(ctx, `SELECT mode_key, COALESCE(world_id, ''), owner_id FROM hosted_rooms WHERE id = $1 AND host_id = $2
			AND checkpoint_enabled AND recovery_ready FOR UPDATE`, image.Room, d.node.ID).Scan(&mode, &world, &owner); err != nil {
			return struct{}{}, recoveryOwnershipError(err)
		}
		if d.recoveryModes[mode] != image.Ruleset {
			return struct{}{}, ErrInvalid
		}
		if _, err := validateCheckpointPlacement(ctx, tx, world, owner, mode, image.RecoveryCheckpointIdentity); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, saveRoomCheckpoint(ctx, tx, image, d.node.ID, d.incarnation)
	})
	return err
}

// The caller has locked the live host generation and its room directory row.
func saveRoomCheckpoint(ctx context.Context, tx *sql.Tx, image roomCheckpointImage, host, incarnation string) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO hosted_room_checkpoints
		(room_id, holder_incarnation, mode_fingerprint, room_epoch, tick, world_revision, principals, digest, checkpoint, recover_until)
		SELECT r.id, h.incarnation, COALESCE(h.mode_fingerprints ->> r.mode_key, ''), $3, $4, $9, $10, $5, $6,
			clock_timestamp() + $7 * INTERVAL '1 second'
		FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
		WHERE r.id = $1 AND h.id = $2 AND h.incarnation = $8 AND h.lease_until > clock_timestamp() AND $4 >= r.checkpoint_min_tick
		ON CONFLICT (room_id) DO UPDATE SET tick = EXCLUDED.tick, world_revision = EXCLUDED.world_revision,
		principals = EXCLUDED.principals, digest = EXCLUDED.digest, checkpoint = EXCLUDED.checkpoint, recover_until = EXCLUDED.recover_until
		WHERE hosted_room_checkpoints.holder_incarnation = EXCLUDED.holder_incarnation
		AND hosted_room_checkpoints.mode_fingerprint = EXCLUDED.mode_fingerprint
		AND hosted_room_checkpoints.room_epoch = EXCLUDED.room_epoch AND hosted_room_checkpoints.tick < EXCLUDED.tick`,
		image.Room, host, image.Epoch, image.Tick, image.digest[:], image.data,
		int64(checkpointRecoveryWindow/time.Second), incarnation, image.WorldRevision, image.Principals)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed != 0 {
		return err
	}
	var previous []byte
	if err := tx.QueryRowContext(ctx, `SELECT cp.digest FROM hosted_room_checkpoints cp
		JOIN hosted_rooms r ON r.id = cp.room_id JOIN room_hosts h ON h.id = r.host_id
		WHERE cp.room_id = $1 AND h.id = $2 AND h.incarnation = $3 AND cp.holder_incarnation = h.incarnation
		AND cp.tick >= r.checkpoint_min_tick AND cp.mode_fingerprint = COALESCE(h.mode_fingerprints ->> r.mode_key, '')
		AND h.lease_until > clock_timestamp() AND cp.recover_until > clock_timestamp()`, image.Room, host, incarnation).Scan(&previous); err != nil {
		return recoveryOwnershipError(err)
	}
	if !bytes.Equal(previous, image.digest[:]) {
		return ErrConflict
	}
	return nil
}

func lockRecoveryHost(ctx context.Context, tx *sql.Tx, id, incarnation string, changingCheckpoint bool) error {
	const liveHost = `SELECT id FROM room_hosts WHERE id = $1 AND incarnation = $2 AND lease_until > clock_timestamp() AND role <> 'matchmaker'`
	lock := ` FOR SHARE`
	if changingCheckpoint {
		lock = ` FOR UPDATE`
	}
	var host string
	err := tx.QueryRowContext(ctx, liveHost+lock, id, incarnation).Scan(&host)
	return recoveryOwnershipError(err)
}

// loadRecoveryCandidate reads a retained image for staging. It grants no
// authority and may be called by more than one eligible replacement.
func (d *roomDirectory) loadRecoveryCandidate(ctx context.Context, id string) (retainedRoomCheckpoint, error) {
	var candidate retainedRoomCheckpoint
	var world string
	var digest, snapshot, original []byte
	fingerprints, err := json.Marshal(d.modeFingerprints)
	if err != nil {
		return retainedRoomCheckpoint{}, err
	}
	err = d.store.db.QueryRowContext(ctx, `SELECT r.id, r.mode_key, h.id, h.incarnation, cp.mode_fingerprint, cp.checkpoint, cp.digest,
		r.snapshot, COALESCE(r.request_id,''), COALESCE(r.create_request,'null'::jsonb), r.match_room, cp.recover_until, COALESCE(r.world_id, '')
		FROM hosted_rooms r JOIN room_hosts h ON r.host_id = h.id
		JOIN hosted_room_checkpoints cp ON cp.room_id = r.id AND cp.holder_incarnation = h.incarnation
		WHERE r.id = $1 AND r.checkpoint_enabled AND `+eligibleRecoverySource+` AND cp.recover_until > clock_timestamp()
		AND cp.mode_fingerprint = COALESCE($3::jsonb ->> r.mode_key, '') AND `+recentRecoveryImage, id, checkpointLeaseLagSeconds, string(fingerprints)).
		Scan(&candidate.room, &candidate.mode, &candidate.source, &candidate.incarnation, &candidate.fingerprint, &candidate.data, &digest,
			&snapshot, &candidate.requestKey, &original, &candidate.matchRoom, &candidate.recoverUntil, &world)
	if IsMissing(err) {
		return retainedRoomCheckpoint{}, ErrNotFound
	}
	if err != nil {
		return retainedRoomCheckpoint{}, err
	}
	candidate.digest = sha256.Sum256(candidate.data)
	if !bytes.Equal(candidate.digest[:], digest) {
		return retainedRoomCheckpoint{}, fmt.Errorf("stored room recovery checkpoint checksum differs: %w", ErrConflict)
	}
	if err := json.Unmarshal(snapshot, &candidate.view); err != nil || candidate.view.ID != candidate.room ||
		candidate.view.Mode != candidate.mode || candidate.view.WorldID != world || world != "" && !d.recoveryEnabled(candidate.view) {
		return retainedRoomCheckpoint{}, fmt.Errorf("invalid stored room metadata: %w", ErrConflict)
	}
	if err := json.Unmarshal(original, &candidate.original); err != nil {
		return retainedRoomCheckpoint{}, fmt.Errorf("invalid stored create request: %w", ErrConflict)
	}
	return candidate, nil
}

// recoveryResumeAllowed checks the original seat after publication. Only a
// matching restored resume token can reach this query from the room.
func (d *roomDirectory) recoveryResumeAllowed(ctx context.Context, room, character string) (bool, error) {
	var allowed bool
	err := d.store.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM hosted_seats s JOIN hosted_rooms r ON r.id = s.room_id JOIN room_hosts h ON h.id = r.host_id
		JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		LEFT JOIN auth_sessions login ON login.id = s.access_session_id AND login.account_id = a.id AND login.scope = 'game'
		WHERE r.id = $1 AND c.id = $2 AND h.id = $3 AND h.incarnation = $4 AND r.recovery_ready
		AND h.lease_until > statement_timestamp() AND a.room_access_generation = s.access_generation
		AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		AND (s.access_session_id IS NULL OR login.id IS NOT NULL AND login.revoked_at IS NULL AND NOT login.room_access_revoked)
		AND (r.world_id IS NULL OR `+roomdirectory.PersonalCheckpointSeat+`)
	)`, room, character, d.node.ID, d.incarnation).Scan(&allowed)
	return allowed, err
}

// claimRecovery transfers an exact expired checkpoint under the source and
// destination lease locks. Its destination is reserved but remains hidden.
// The caller prepares an offline runtime before taking this claim.
func (d *roomDirectory) claimRecovery(ctx context.Context, candidate retainedRoomCheckpoint, token string) (roomRecoveryClaim, error) {
	if candidate.digest != sha256.Sum256(candidate.data) || len(token) != 26 || !ValidKey(token, 26) {
		return roomRecoveryClaim{}, ErrInvalid
	}
	if candidate.fingerprint != d.modeFingerprints[candidate.mode] {
		return roomRecoveryClaim{}, ErrConflict
	}
	identity, err := netcode.InspectRecoveryCheckpoint(candidate.data)
	if err != nil || identity.Room != candidate.room || len(identity.Principals) == 0 || d.recoveryModes[candidate.mode] != identity.Ruleset {
		return roomRecoveryClaim{}, ErrInvalid
	}
	return InTx(ctx, d.store, func(tx *sql.Tx) (roomRecoveryClaim, error) {
		locked, err := roomdirectory.LockHosts(ctx, tx, `SELECT id FROM room_hosts WHERE id IN ($1, $2) ORDER BY id FOR UPDATE`, candidate.source, d.node.ID)
		if err != nil {
			return roomRecoveryClaim{}, err
		}
		if !slices.Contains(locked, d.node.ID) {
			return roomRecoveryClaim{}, roomdirectory.ErrUnavailable
		}
		var lease time.Time
		var capacity int
		if err := tx.QueryRowContext(ctx, `SELECT lease_until, max_rooms FROM room_hosts WHERE id = $1 AND incarnation = $2
			AND COALESCE(mode_fingerprints ->> $3::text, '') = $4
			AND lease_until > clock_timestamp() AND accepts_rooms AND NOT placement_paused AND NOT load_high AND role <> 'matchmaker'`,
			d.node.ID, d.incarnation, candidate.mode, candidate.fingerprint).Scan(&lease, &capacity); err != nil {
			return roomRecoveryClaim{}, recoveryOwnershipError(err)
		}
		claim := roomRecoveryClaim{room: candidate.room, token: token, fingerprint: candidate.fingerprint, digest: candidate.digest}
		var existing bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM hosted_rooms r JOIN hosted_room_checkpoints cp ON cp.room_id = r.id
			WHERE r.id = $1 AND r.host_id = $2 AND r.recovery_claim = $3 AND cp.holder_incarnation = $4 AND cp.digest = $5
			AND cp.tick >= r.checkpoint_min_tick AND cp.mode_fingerprint = $6 AND cp.recover_until > clock_timestamp()
			AND (r.recovery_ready OR r.recovery_claim_until > clock_timestamp()) AND `+roomdirectory.CheckpointWorldBoundary+`)`,
			candidate.room, d.node.ID, token, d.incarnation, candidate.digest[:], candidate.fingerprint).Scan(&existing); err != nil {
			return roomRecoveryClaim{}, err
		}
		if existing {
			return claim, nil
		}
		if candidate.source != d.node.ID && len(locked) != 2 {
			return roomRecoveryClaim{}, roomdirectory.ErrUnavailable
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM hosted_rooms WHERE host_id = $1`, d.node.ID).Scan(&used); err != nil {
			return roomRecoveryClaim{}, err
		}
		if used >= capacity && candidate.source != d.node.ID {
			return roomRecoveryClaim{}, netcode.ErrRoomBusy
		}
		if err := d.checkRecoveryCandidate(ctx, tx, candidate, identity); err != nil {
			return roomRecoveryClaim{}, err
		}
		changed, err := tx.ExecContext(ctx, `UPDATE hosted_rooms SET host_id = $1, recovery_ready = FALSE, recovery_claim = $2,
			recovery_claim_until = clock_timestamp() + $5 * INTERVAL '1 second' WHERE id = $3 AND clock_timestamp() < $4
			AND EXISTS (SELECT 1 FROM hosted_room_checkpoints cp WHERE cp.room_id = $3 AND cp.recover_until > clock_timestamp())`,
			d.node.ID, token, candidate.room, lease, int64(recoveryStageWindow/time.Second))
		if err := requireRecoveryRow(changed, err); err != nil {
			return roomRecoveryClaim{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE hosted_room_checkpoints SET holder_incarnation = $1 WHERE room_id = $2`,
			d.incarnation, candidate.room); err != nil {
			return roomRecoveryClaim{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM room_listings WHERE room_id = $1`, candidate.room); err != nil {
			return roomRecoveryClaim{}, err
		}
		if !candidate.view.Unlisted {
			return claim, roomdirectory.MarkModeChanged(ctx, tx, candidate.mode)
		}
		return claim, nil
	})
}

func (d *roomDirectory) checkRecoveryCandidate(ctx context.Context, tx *sql.Tx, candidate retainedRoomCheckpoint,
	identity netcode.RecoveryCheckpointIdentity) error {
	var owner, world string
	err := tx.QueryRowContext(ctx, `SELECT r.owner_id, COALESCE(r.world_id, '') FROM hosted_rooms r JOIN room_hosts h ON r.host_id = h.id
		JOIN hosted_room_checkpoints cp ON cp.room_id = r.id AND cp.holder_incarnation = h.incarnation
		WHERE r.id = $1 AND r.mode_key = $2 AND r.checkpoint_enabled AND h.id = $3 AND h.incarnation = $4
		AND `+eligibleRecoverySource+` AND cp.recover_until > clock_timestamp()
		AND cp.room_epoch = $5 AND cp.tick = $6 AND cp.tick >= r.checkpoint_min_tick AND cp.digest = $7 AND cp.mode_fingerprint = $9
		AND cp.world_revision = $10 AND cp.principals = $11
		AND (NOT r.recovery_ready OR cp.recover_until >= h.lease_until + $8 * INTERVAL '1 second') FOR UPDATE OF r, cp`,
		candidate.room, candidate.mode, candidate.source, candidate.incarnation, identity.Epoch, identity.Tick, candidate.digest[:], checkpointLeaseLagSeconds, candidate.fingerprint,
		identity.WorldRevision, identity.Principals).Scan(&owner, &world)
	if IsMissing(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if owner != candidate.view.Owner || world != candidate.view.WorldID {
		return ErrConflict
	}
	if err := lockRecoveryOwner(ctx, tx, owner); err != nil {
		return err
	}
	if err := checkRecoveryResultBoundary(ctx, tx, identity); err != nil {
		return err
	}
	_, err = validateCheckpointPlacement(ctx, tx, world, owner, candidate.mode, identity)
	return err
}

// completeRecovery exposes the new endpoint from the staged runtime's Publish
// hook after checking the exact reconstructed image and current seat access.
func (d *roomDirectory) completeRecovery(ctx context.Context, claim roomRecoveryClaim, room *netcode.Room) error {
	return d.publishRecovery(ctx, claim, room, nil)
}

func (d *roomDirectory) publishRecovery(ctx context.Context, claim roomRecoveryClaim, room *netcode.Room,
	prepare func(*sql.Tx, []recoverySeatAccess) error) error {
	if room == nil || room.Closed() || room.Name() != claim.room || !room.RestoredFromCheckpoint(claim.digest) {
		return ErrInvalid
	}
	endpoint, err := json.Marshal(d.node)
	if err != nil {
		return err
	}
	ready := room.Occupancy()
	occupancy, err := json.Marshal(roomdirectory.Occupancy{Capacity: ready.Capacity, Connected: ready.Connected, Reconnecting: ready.Reconnecting,
		Reserved: ready.Reserved, Accepting: ready.Accepting, ReservationSeconds: int(ready.ReservationTTL / time.Second)})
	if err != nil {
		return err
	}
	_, err = InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		if err := lockRecoveryHost(ctx, tx, d.node.ID, d.incarnation, false); err != nil {
			return struct{}{}, err
		}
		var owner, mode, world string
		var published, unlisted bool
		if err := tx.QueryRowContext(ctx, `SELECT r.owner_id, r.mode_key, r.recovery_ready, r.unlisted, COALESCE(r.world_id, '')
			FROM hosted_rooms r JOIN room_hosts h ON h.id = r.host_id
			WHERE r.id = $1 AND h.id = $2 AND r.recovery_claim = $3
			AND COALESCE(h.mode_fingerprints ->> r.mode_key, '') = $4
			AND (r.recovery_ready OR r.recovery_claim_until > clock_timestamp()) FOR UPDATE OF r`,
			claim.room, d.node.ID, claim.token, claim.fingerprint).Scan(&owner, &mode, &published, &unlisted, &world); err != nil {
			return struct{}{}, recoveryOwnershipError(err)
		}
		if d.recoveryModes[mode] == "" || d.modeFingerprints[mode] != claim.fingerprint {
			return struct{}{}, ErrInvalid
		}
		if published {
			return struct{}{}, nil
		}
		var data []byte
		var epoch uint64
		var tick netcode.Tick
		var revision uint64
		var principals []string
		scanner := pgtype.NewMap()
		if err := tx.QueryRowContext(ctx, `SELECT cp.checkpoint, cp.room_epoch, cp.tick, cp.world_revision, cp.principals FROM hosted_room_checkpoints cp
			JOIN hosted_rooms r ON r.id = cp.room_id WHERE cp.room_id = $1 AND cp.holder_incarnation = $2 AND cp.digest = $3
			AND cp.mode_fingerprint = $4 AND cp.recover_until > clock_timestamp() AND cp.tick >= r.checkpoint_min_tick FOR UPDATE OF cp`,
			claim.room, d.incarnation, claim.digest[:], claim.fingerprint).Scan(&data, &epoch, &tick, &revision, scanner.SQLScanner(&principals)); err != nil {
			return struct{}{}, recoveryOwnershipError(err)
		}
		identity, err := netcode.InspectRecoveryCheckpoint(data)
		if err != nil || identity.Room != claim.room || identity.Epoch != room.Epoch() || identity.Epoch != epoch ||
			identity.Tick != tick || identity.WorldRevision != revision || !slices.Equal(identity.Principals, principals) ||
			identity.Ruleset != d.recoveryModes[mode] || sha256.Sum256(data) != claim.digest {
			return struct{}{}, ErrConflict
		}
		if ready.Connected+ready.Reconnecting != len(identity.Principals) || ready.Reserved != 0 {
			return struct{}{}, ErrConflict
		}
		if err := lockRecoveryOwner(ctx, tx, owner); err != nil {
			return struct{}{}, err
		}
		if err := checkRecoveryResultBoundary(ctx, tx, identity); err != nil {
			return struct{}{}, err
		}
		seats, err := validateCheckpointPlacement(ctx, tx, world, owner, mode, identity)
		if err != nil {
			return struct{}{}, err
		}
		if world != "" {
			if err := attachRecoveredWorldSeats(ctx, tx, claim.room, world, d.node.ID, d.incarnation, identity.Principals); err != nil {
				return struct{}{}, err
			}
		}
		if prepare != nil {
			if err := prepare(tx, seats); err != nil {
				return struct{}{}, err
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE hosted_rooms r SET recovery_ready = TRUE, recovery_claim_until = NULL,
			snapshot = (r.snapshot || $1::jsonb) || jsonb_build_object('node', $2::jsonb)
			FROM room_hosts h JOIN hosted_room_checkpoints cp ON cp.holder_incarnation = h.incarnation
			WHERE r.id = $3 AND h.id = r.host_id AND h.incarnation = $4 AND h.lease_until > clock_timestamp()
			AND r.recovery_claim = $5 AND r.recovery_claim_until > clock_timestamp()
			AND cp.room_id = r.id AND cp.recover_until > clock_timestamp()`,
			string(occupancy), string(endpoint), claim.room, d.incarnation, claim.token)
		if err := requireRecoveryRow(result, err); err != nil {
			return struct{}{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO room_listings (room_id) VALUES ($1) ON CONFLICT (room_id) DO NOTHING`, claim.room); err != nil {
			return struct{}{}, err
		}
		if !unlisted {
			return struct{}{}, roomdirectory.MarkModeChanged(ctx, tx, mode)
		}
		return struct{}{}, nil
	})
	return err
}

// Remove terminal staged rooms even when the last candidate owner remains
// live. Ready runtimes retain full control over when their rooms close.
func (d *roomDirectory) dropAbandonedRecoveryStages(ctx context.Context) error {
	_, err := d.store.db.ExecContext(ctx, `DELETE FROM hosted_rooms r USING (
			SELECT r.id FROM hosted_rooms r JOIN hosted_room_checkpoints cp ON cp.room_id = r.id
			WHERE NOT r.recovery_ready AND (cp.recover_until <= clock_timestamp() OR cp.tick < r.checkpoint_min_tick
				OR NOT `+roomdirectory.CheckpointWorldBoundary+`)
			ORDER BY r.id LIMIT 32 FOR UPDATE OF r SKIP LOCKED
		) expired WHERE r.id = expired.id AND NOT r.recovery_ready`)
	return err
}

func checkRecoveryResultBoundary(ctx context.Context, tx *sql.Tx, identity netcode.RecoveryCheckpointIdentity) error {
	var newer bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_reward_results
		WHERE room_id = $1 AND room_epoch = $2 AND tick > $3)`, identity.Room, identity.Epoch, identity.Tick).Scan(&newer)
	if err == nil && newer {
		return fmt.Errorf("authority checkpoint predates a committed room result: %w", ErrConflict)
	}
	return err
}

func recoveryOwnershipError(err error) error {
	if IsMissing(err) {
		return roomdirectory.ErrUnavailable
	}
	return err
}

func requireRecoveryRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err == nil && changed != 1 {
		return roomdirectory.ErrUnavailable
	}
	return err
}

func lockRecoveryOwner(ctx context.Context, tx *sql.Tx, owner string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL
		AND (banned_until IS NULL OR banned_until <= clock_timestamp()) FOR SHARE`, owner).Scan(&id)
	if IsMissing(err) {
		return ErrForbidden
	}
	return err
}

type recoverySeatAccess struct {
	id, owner, session string
	generation         int64
}

func readCheckpointSeats(ctx context.Context, tx *sql.Tx, room string, principals []string) ([]recoverySeatAccess, error) {
	rows, err := tx.QueryContext(ctx, `SELECT s.character_id, a.id, COALESCE(s.access_session_id, ''), s.access_generation,
		s.access_generation = a.room_access_generation AND a.deletion_requested_at IS NULL
		AND (a.banned_until IS NULL OR a.banned_until <= clock_timestamp())
		FROM hosted_seats s JOIN characters c ON c.id = s.character_id JOIN accounts a ON a.id = c.account_id
		WHERE s.room_id = $1
		ORDER BY s.character_id FOR SHARE OF s, c, a`, room)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var seats []recoverySeatAccess
	for rows.Next() {
		var entry recoverySeatAccess
		var eligible bool
		if err := rows.Scan(&entry.id, &entry.owner, &entry.session, &entry.generation, &eligible); err != nil {
			return nil, err
		}
		if !eligible {
			return nil, ErrForbidden
		}
		seats = append(seats, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(seats) != len(principals) || !slices.EqualFunc(seats, principals, func(seat recoverySeatAccess, principal string) bool { return seat.id == principal }) {
		return nil, ErrConflict
	}
	for _, seat := range seats {
		if err := seatError(admission.LockSessionAccess(ctx, tx, seat.owner, seat.session)); err != nil {
			return nil, err
		}
	}
	return seats, nil
}
